$ErrorActionPreference = 'Stop'
Write-Host "Galactic Racer HOSAS / HOTAS Bridge v2.2.3 official installer" -ForegroundColor Cyan

function Get-LocalAppDataPath {
    $p = [Environment]::GetFolderPath('LocalApplicationData')
    if ([string]::IsNullOrWhiteSpace($p)) { $p = $env:LOCALAPPDATA }
    if ([string]::IsNullOrWhiteSpace($p)) { throw 'Windows did not provide a Local AppData folder.' }
    return $p
}

function Test-X64PEFile([string]$Path) {
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { return $false }
    try {
        $fs = [System.IO.File]::Open($Path, 'Open', 'Read', 'ReadWrite')
        try {
            if ($fs.Length -lt 64) { return $false }
            $br = New-Object System.IO.BinaryReader($fs)
            if ($br.ReadUInt16() -ne 0x5A4D) { return $false } # MZ
            $fs.Position = 0x3C
            $peOffset = $br.ReadInt32()
            if ($peOffset -lt 0 -or ($peOffset + 6) -gt $fs.Length) { return $false }
            $fs.Position = $peOffset
            if ($br.ReadUInt32() -ne 0x00004550) { return $false } # PE\0\0
            $machine = $br.ReadUInt16()
            return $machine -eq 0x8664 # AMD64
        } finally {
            $fs.Dispose()
        }
    } catch {
        return $false
    }
}

function Find-X64ViGEmClient([string]$Root) {
    if (-not (Test-Path -LiteralPath $Root)) { return $null }
    $candidates = @(Get-ChildItem -LiteralPath $Root -Recurse -File -Filter 'ViGEmClient.dll' -ErrorAction SilentlyContinue)
    foreach ($candidate in $candidates) {
        if (Test-X64PEFile $candidate.FullName) { return $candidate.FullName }
    }
    return $null
}

function Test-ViGEmBusInstalled {
    try {
        $svc = Get-Service -ErrorAction SilentlyContinue | Where-Object {
            $_.Name -like '*ViGEm*' -or $_.DisplayName -like '*ViGEm*'
        } | Select-Object -First 1
        if ($svc) { return $true }
    } catch {}

    try {
        $drv = Get-CimInstance Win32_SystemDriver -ErrorAction SilentlyContinue | Where-Object {
            $_.Name -like '*ViGEm*' -or $_.DisplayName -like '*ViGEm*'
        } | Select-Object -First 1
        if ($drv) { return $true }
    } catch {}

    try {
        if (Get-Command Get-PnpDevice -ErrorAction SilentlyContinue) {
            $pnp = Get-PnpDevice -PresentOnly -ErrorAction SilentlyContinue | Where-Object {
                $_.FriendlyName -like '*ViGEm*' -or $_.InstanceId -like '*ViGEm*'
            } | Select-Object -First 1
            if ($pnp) { return $true }
        }
    } catch {}

    return $false
}

function New-AppShortcut([string]$Directory, [string]$Name, [string]$TargetPath, [string]$WorkingDirectory, [string]$IconPath) {
    if ([string]::IsNullOrWhiteSpace($Directory)) { return }
    try {
        New-Item -ItemType Directory -Force -Path $Directory | Out-Null
        $ws = New-Object -ComObject WScript.Shell
        $shortcut = $ws.CreateShortcut((Join-Path $Directory $Name))
        $shortcut.TargetPath = $TargetPath
        $shortcut.WorkingDirectory = $WorkingDirectory
        if (Test-Path -LiteralPath $IconPath) { $shortcut.IconLocation = "$IconPath,0" }
        $shortcut.Save()
    } catch {
        Write-Warning "Could not create shortcut in '$Directory': $($_.Exception.Message)"
    }
}

$sourceDir = Split-Path -Parent $MyInvocation.MyCommand.Path
$rootExe = Join-Path $sourceDir 'GalacticRacerHOSAS.exe'
$rootHelper = Join-Path $sourceDir 'GalacticRacerWinMMHelper.exe'
$srcDir = Join-Path $sourceDir 'Source'
$srcExe = Join-Path $srcDir 'GalacticRacerHOSAS.exe'
$srcHelper = Join-Path $srcDir 'GalacticRacerWinMMHelper.exe'

# Require both executables from the same directory to avoid stale/fresh mismatches.
if ((Test-Path -LiteralPath $rootExe -PathType Leaf) -and (Test-Path -LiteralPath $rootHelper -PathType Leaf)) {
    $binDir = $sourceDir
    $sourceExe = $rootExe
    $sourceHelper = $rootHelper
} elseif ((Test-Path -LiteralPath $srcExe -PathType Leaf) -and (Test-Path -LiteralPath $srcHelper -PathType Leaf)) {
    $binDir = $srcDir
    $sourceExe = $srcExe
    $sourceHelper = $srcHelper
} else {
    throw "Both GalacticRacerHOSAS.exe and GalacticRacerWinMMHelper.exe must exist together beside Install.ps1 or in Source\. Download a packaged release archive or run Source\Build-Local.cmd first."
}
if (-not (Test-X64PEFile $sourceExe)) {
    throw 'GalacticRacerHOSAS.exe is missing, corrupt, or not an x64 Windows executable.'
}
if (-not (Test-X64PEFile $sourceHelper)) {
    throw 'GalacticRacerWinMMHelper.exe is missing, corrupt, or not an x64 Windows executable.'
}
if (-not [Environment]::Is64BitOperatingSystem) {
    throw 'This release is a 64-bit Windows application and requires 64-bit Windows.'
}

$localAppData = Get-LocalAppDataPath
$appDir = Join-Path $localAppData 'GalacticRacerHOSAS'
New-Item -ItemType Directory -Force -Path $appDir | Out-Null

Write-Host "Install folder: $appDir"
Write-Host 'Checking packaged application...' -ForegroundColor DarkCyan

function Get-FileSha256Hex([string]$Path) {
    $sha = [System.Security.Cryptography.SHA256]::Create()
    try {
        $fs = [System.IO.File]::OpenRead($Path)
        try {
            return ([System.BitConverter]::ToString($sha.ComputeHash($fs)) -replace '-', '').ToLowerInvariant()
        } finally {
            $fs.Dispose()
        }
    } finally {
        $sha.Dispose()
    }
}

function Stop-InstalledBridgeProcesses([string]$AppDir) {
    $normDir = ([System.IO.Path]::GetFullPath($AppDir)).TrimEnd('\') + '\'
    $targets = @()
    foreach ($name in @('GalacticRacerHOSAS', 'GalacticRacerWinMMHelper')) {
        $procs = Get-Process -Name $name -ErrorAction SilentlyContinue
        foreach ($p in $procs) {
            $exePath = $null
            try { $exePath = $p.MainModule.FileName } catch {}
            if ($exePath -and $exePath.StartsWith($normDir, [System.StringComparison]::OrdinalIgnoreCase)) {
                $targets += $p
            }
        }
    }
    foreach ($p in $targets) {
        try {
            if ($p.MainWindowHandle -ne [IntPtr]::Zero) {
                $null = $p.CloseMainWindow()
            }
        } catch {}
    }
    if ($targets.Count -gt 0) {
        $deadline = (Get-Date).AddSeconds(2)
        while ((Get-Date) -lt $deadline) {
            $alive = @($targets | Where-Object { -not $_.HasExited })
            if ($alive.Count -eq 0) { break }
            Start-Sleep -Milliseconds 100
        }
        foreach ($p in $targets) {
            if (-not $p.HasExited) {
                try { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue } catch {}
            }
        }
        Start-Sleep -Milliseconds 150
    }
}

# If a packaged SHA256SUMS.txt manifest is present beside Install.ps1, run a strict
# integrity check (protects against archive corruption/accidental modification; this
# is an integrity check, not cryptographic authenticity). Local source-clone builds
# without SHA256SUMS.txt skip this step with an explicit notice.
$sumsPath = Join-Path $sourceDir 'SHA256SUMS.txt'
if (Test-Path -LiteralPath $sumsPath -PathType Leaf) {
    Write-Host 'Verifying packaged SHA256SUMS.txt integrity manifest...' -ForegroundColor DarkCyan
    $manifestHashes = @{}
    $lineNo = 0
    foreach ($line in (Get-Content -LiteralPath $sumsPath)) {
        $lineNo++
        $trimmed = $line.Trim()
        if ([string]::IsNullOrWhiteSpace($trimmed) -or $trimmed.StartsWith('#')) { continue }
        if ($trimmed -notmatch '^([0-9a-fA-F]{64})\s+(.+)$') {
            throw "Malformed line $lineNo in SHA256SUMS.txt: '$trimmed'"
        }
        $expected = $matches[1].ToLowerInvariant()
        $relName = $matches[2].Trim()
        if ($relName -match '[\\/:*?]' -or $relName -eq '.' -or $relName -eq '..' -or $relName.Contains('..')) {
            throw "Unsafe path in SHA256SUMS.txt line ${lineNo}: '$relName'"
        }
        if ($manifestHashes.ContainsKey($relName)) {
            throw "Duplicate entry in SHA256SUMS.txt line ${lineNo}: '$relName'"
        }
        $manifestHashes[$relName] = $expected
    }
    if ($manifestHashes.Count -eq 0) {
        throw 'SHA256SUMS.txt is empty.'
    }
    $requiredManifestFiles = @(
        'GalacticRacerHOSAS.exe', 'GalacticRacerWinMMHelper.exe', 'GalacticRacerHOSAS.ico',
        'Install.cmd', 'Install.ps1', 'Install-Driver.ps1', 'Uninstall.ps1',
        'LICENSE', 'THIRD_PARTY_NOTICES.txt', 'QUICKSTART.txt', 'README.txt',
        'WINMM_COMPATIBILITY.txt', 'CHANGELOG.md'
    )
    foreach ($req in $requiredManifestFiles) {
        if (-not $manifestHashes.ContainsKey($req)) {
            throw "SHA256SUMS.txt is missing required release file entry: $req"
        }
    }
    foreach ($entry in $manifestHashes.GetEnumerator()) {
        $targetFile = Join-Path $sourceDir $entry.Key
        if (-not (Test-Path -LiteralPath $targetFile -PathType Leaf)) {
            throw "Release manifest file missing: $($entry.Key)"
        }
        $actual = Get-FileSha256Hex $targetFile
        if ($actual -ne $entry.Value) {
            throw "Release manifest SHA256 mismatch for $($entry.Key): expected $($entry.Value), got $actual"
        }
    }
    Write-Host "SHA256SUMS.txt integrity OK ($($manifestHashes.Count) files verified)." -ForegroundColor Green
} else {
    Write-Host 'No SHA256SUMS.txt manifest present (local/source build); skipping release integrity check.' -ForegroundColor DarkGray
}

# Close only the installed bridge processes gracefully before replacing files so
# held keys and virtual Xbox controllers are released cleanly. Config files are preserved.
Stop-InstalledBridgeProcesses $appDir
Copy-Item -LiteralPath $sourceExe -Destination (Join-Path $appDir 'GalacticRacerHOSAS.exe') -Force
Copy-Item -LiteralPath $sourceHelper -Destination (Join-Path $appDir 'GalacticRacerWinMMHelper.exe') -Force

$sourceIcon = Join-Path $sourceDir 'GalacticRacerHOSAS.ico'
if (Test-Path -LiteralPath $sourceIcon) {
    Copy-Item -LiteralPath $sourceIcon -Destination (Join-Path $appDir 'GalacticRacerHOSAS.ico') -Force
}

# Keep runtime documentation inside the installation. Release audits, hashes and
# per-version notes belong in the downloadable archive/build workspace, not AppData.
foreach ($doc in @('LICENSE','THIRD_PARTY_NOTICES.txt','QUICKSTART.txt','README.txt','WINMM_COMPATIBILITY.txt','CHANGELOG.md')) {
    $docPath = Join-Path $sourceDir $doc
    if (Test-Path -LiteralPath $docPath) {
        Copy-Item -LiteralPath $docPath -Destination (Join-Path $appDir $doc) -Force
    }
}


# ViGEmClient.dll is MIT-licensed. Prefer a verified packaged/local copy (either beside
# Install.ps1 or beside the built EXEs in Source\). Otherwise fetch the pinned vgamepad
# 0.1.0 source archive and verify BOTH the archive SHA256 and the extracted x64 DLL SHA256.
$expectedVigemDllSha256 = '2bf0cb1d809039573c922737d298a1653d4dbc61408060ff45a9bcfde82e97d2'
$dllPath = Join-Path $appDir 'ViGEmClient.dll'
$dllReady = (Test-X64PEFile $dllPath) -and ((Get-FileSha256Hex $dllPath) -eq $expectedVigemDllSha256)
if (-not $dllReady) {
    foreach ($candidateDir in @($sourceDir, $binDir)) {
        $packagedDll = Join-Path $candidateDir 'ViGEmClient.dll'
        if (Test-X64PEFile $packagedDll) {
            $pkgHash = Get-FileSha256Hex $packagedDll
            if ($pkgHash -eq $expectedVigemDllSha256) {
                Write-Host "Using verified local x64 ViGEmClient.dll from $candidateDir."
                Copy-Item -LiteralPath $packagedDll -Destination $dllPath -Force
                $dllReady = $true
                break
            } else {
                Write-Warning "Ignoring local ViGEmClient.dll at '$packagedDll' due to SHA256 mismatch ($pkgHash)."
            }
        }
    }
}

if (-not $dllReady) {
    Write-Host 'Downloading ViGEmClient.dll dependency...'
    if (-not (Get-Command tar.exe -ErrorAction SilentlyContinue)) {
        throw 'Windows tar.exe was not found. Install the current Windows system components or place an x64 ViGEmClient.dll beside Install.ps1 and run the installer again.'
    }

    try {
        [Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12
    } catch {}

    $tmp = Join-Path ([System.IO.Path]::GetTempPath()) ('gr-hosas-' + [guid]::NewGuid().ToString('N'))
    try {
        New-Item -ItemType Directory -Path $tmp | Out-Null
        $meta = Invoke-RestMethod 'https://pypi.org/pypi/vgamepad/0.1.0/json'
        $sdist = $meta.urls | Where-Object { $_.packagetype -eq 'sdist' } | Select-Object -First 1
        if (-not $sdist) { throw 'Could not find the vgamepad 0.1.0 source package on PyPI.' }

        $tgz = Join-Path $tmp 'vgamepad.tar.gz'
        $ProgressPreference = 'SilentlyContinue'
        Invoke-WebRequest -UseBasicParsing $sdist.url -OutFile $tgz
        $hash = Get-FileSha256Hex $tgz
        if ($hash -ne '57f6bd01aec0c172947517fb782d150ef9b285f7f4d524c317374fa5c24a89de') {
            throw "vgamepad package checksum mismatch. Got $hash"
        }

        & tar.exe -xzf $tgz -C $tmp
        if ($LASTEXITCODE -ne 0) { throw "tar.exe failed to extract the dependency archive (exit code $LASTEXITCODE)." }

        $found = Find-X64ViGEmClient $tmp
        if (-not $found) {
            throw 'ViGEmClient.dll files were found/extracted, but no valid x64 DLL could be identified.'
        }
        $dllHash = Get-FileSha256Hex $found
        if ($dllHash -ne $expectedVigemDllSha256) {
            throw "Extracted x64 ViGEmClient.dll checksum mismatch. Got $dllHash"
        }
        Copy-Item -LiteralPath $found -Destination $dllPath -Force
        $dllReady = Test-X64PEFile $dllPath
        if (-not $dllReady) { throw 'The copied ViGEmClient.dll did not validate as an x64 PE file.' }
    } finally {
        if (Test-Path -LiteralPath $tmp) {
            Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
        }
    }
}

Write-Host 'ViGEmClient.dll: x64 OK' -ForegroundColor Green

# Hardware readiness must be tested through ViGEmClient, not inferred from a
# service name alone. The shipped executable exposes a no-UI, no-controller
# preflight that connects and disconnects safely using the installed client DLL.
$installedExe = Join-Path $appDir 'GalacticRacerHOSAS.exe'
function Test-ViGEmBusConnectivity([string]$Exe) {
    try {
        $p = Start-Process -FilePath $Exe -ArgumentList '--check-vigem' -WorkingDirectory $appDir -PassThru -Wait -ErrorAction Stop
        return ($p.ExitCode -eq 0)
    } catch { return $false }
}

$driverReady = Test-ViGEmBusConnectivity $installedExe
$driverPackageExit = $null
if (-not $driverReady) {
    if (Test-ViGEmBusInstalled) {
        Write-Warning 'A ViGEmBus service or device was found, but ViGEmClient could not connect to it.'
    } else {
        Write-Warning 'No working ViGEmBus installation was detected.'
    }
    Write-Host 'Requesting administrator approval for ViGEmBus ONLY (the application itself stays unelevated)...' -ForegroundColor Cyan
    try {
        # Execute the pinned driver install command inline via -EncodedCommand rather than
        # running a user-writable .ps1 file elevated (eliminating UAC TOCTOU script tampering).
        # Resolve winget.exe from admin-protected Program Files\WindowsApps across -AllUsers
        # (so separate-admin UAC consent accounts work) sorted by highest package version.
        $psExe = Join-Path $env:SystemRoot 'System32\WindowsPowerShell\v1.0\powershell.exe'
        $elevatedScript = @'
$ErrorActionPreference = 'Stop'
$wingetPath = $null
$wantArch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'Arm64' } else { 'X64' }
try {
    $pkgs = Get-AppxPackage -AllUsers -Name 'Microsoft.DesktopAppInstaller' -ErrorAction SilentlyContinue |
        Sort-Object @(
            @{ Expression = { if ("$($_.Architecture)" -ieq $wantArch) { 1 } else { 0 } }; Descending = $true },
            @{ Expression = { try { [version]$_.Version } catch { [version]'0.0.0.0' } }; Descending = $true }
        )
    foreach ($pkg in $pkgs) {
        if ($pkg -and $pkg.InstallLocation) {
            $cand = Join-Path $pkg.InstallLocation 'winget.exe'
            if (Test-Path -LiteralPath $cand -PathType Leaf) { $wingetPath = $cand; break }
        }
    }
} catch {}
if (-not $wingetPath) {
    $winApps = Join-Path ([Environment]::GetFolderPath('ProgramFiles')) 'WindowsApps'
    $archToken = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { '_arm64_' } else { '_x64_' }
    $cands = @(Get-ChildItem -Path (Join-Path $winApps 'Microsoft.DesktopAppInstaller_*_8wekyb3d8bbwe\winget.exe') -File -ErrorAction SilentlyContinue |
        Sort-Object @(
            @{ Expression = { if ($_.Directory.Name -like "*$archToken*") { 1 } else { 0 } }; Descending = $true },
            @{ Expression = { if ($_.Directory.Name -match '_([0-9]+\.[0-9]+\.[0-9]+\.[0-9]+)_') { [version]$matches[1] } else { [version]'0.0.0.0' } }; Descending = $true }
        ))
    if ($cands.Count -gt 0) { $wingetPath = $cands[0].FullName }
}
if (-not $wingetPath -or -not (Test-Path -LiteralPath $wingetPath -PathType Leaf)) {
    [Console]::Error.WriteLine('Trusted winget.exe under Program Files\WindowsApps is unavailable. Install ViGEmBus v1.22.0 manually from https://github.com/nefarius/ViGEmBus/releases/tag/v1.22.0')
    exit 11
}
Write-Host 'Installing/repairing pinned ViGEmBus v1.22.0 with elevated permissions...' -ForegroundColor Cyan
& $wingetPath install --id ViGEm.ViGEmBus --version 1.22.0 -e --silent --accept-package-agreements --accept-source-agreements
exit $LASTEXITCODE
'@
        $encodedCmd = [Convert]::ToBase64String([Text.Encoding]::Unicode.GetBytes($elevatedScript))
        $psArgs = @('-NoProfile', '-NonInteractive', '-EncodedCommand', $encodedCmd)
        $elevated = Start-Process -FilePath $psExe -ArgumentList $psArgs -Verb RunAs -PassThru -Wait -ErrorAction Stop
        $driverPackageExit = $elevated.ExitCode
        if ($driverPackageExit -ne 0) {
            Write-Warning "Driver setup did not complete (status $driverPackageExit)."
        }
    } catch {
        Write-Warning "Driver elevation or installation was declined or failed: $($_.Exception.Message)"
    }
    # Driver registration can lag behind installer completion; probe the actual
    # ViGEmClient connection after each retry rather than checking only names.
    for ($i = 0; $i -lt 10 -and -not $driverReady; $i++) {
        Start-Sleep -Seconds 1
        $driverReady = Test-ViGEmBusConnectivity $installedExe
    }
}
if ($driverReady) {
    Write-Host 'ViGEmBus: READY - ViGEmClient connected successfully.' -ForegroundColor Green
} else {
    if ($driverPackageExit -eq 0) {
        Write-Warning 'Driver installation returned success, but the bus connection is not ready yet. Restart Windows, then try again.'
    } else {
        Write-Warning 'ViGEmBus is not ready. Xbox output will not work until the driver is installed/repaired and connectivity succeeds.'
    }
    Write-Host 'Official manual driver installer: https://github.com/nefarius/ViGEmBus/releases/tag/v1.22.0' -ForegroundColor Yellow
}

# Desktop + Start Menu shortcuts. Resolve Windows special folders rather than constructing paths.
$installedExe = Join-Path $appDir 'GalacticRacerHOSAS.exe'
$iconPath = Join-Path $appDir 'GalacticRacerHOSAS.ico'
$desktop = [Environment]::GetFolderPath('Desktop')
$programs = [Environment]::GetFolderPath('Programs')
New-AppShortcut $desktop 'Galactic Racer HOSAS Bridge.lnk' $installedExe $appDir $iconPath
New-AppShortcut $programs 'Galactic Racer HOSAS Bridge.lnk' $installedExe $appDir $iconPath


# Explicitly limited, nonrecursive cleanup of obsolete generated installer artifacts.
# DO NOT use a general wipe of AppData: hosas_config.json, user files, logs,
# device assignments and unknown files must survive upgrades. Do not follow
# symlinks/junctions or recurse into user-created folders.
$legacyReleasePattern = '^(?:BUILD_VALIDATION|INSTALLER_AUDIT|SHA256|RELEASE_NOTES)_v[0-9][0-9A-Za-z.\-]*\.txt$'
Get-ChildItem -LiteralPath $appDir -File -Force -ErrorAction SilentlyContinue | Where-Object {
    $_.Name -match $legacyReleasePattern -and -not ($_.Attributes -band [IO.FileAttributes]::ReparsePoint)
} | ForEach-Object {
    try {
        Remove-Item -LiteralPath $_.FullName -Force -ErrorAction Stop
        Write-Host "Removed obsolete generated release artifact: $($_.Name)"
    } catch {
        Write-Warning "Could not clean obsolete file $($_.Name); skipped: $($_.Exception.Message)"
    }
}

Write-Host ''
Write-Host 'GalacticRacerHOSAS application installed. Existing controller settings were preserved.' -ForegroundColor Green
Write-Host "App folder: $appDir"
if (-not $driverReady) {
    Write-Host 'Xbox controller NOT READY. Restart Windows, or install/repair ViGEmBus 1.22.0 manually using the official link above.' -ForegroundColor Yellow
}
Start-Process -FilePath $installedExe -WorkingDirectory $appDir
