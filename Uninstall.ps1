param(
    [switch]$RemoveSettings
)
$ErrorActionPreference = 'Continue'
$removalWarnings = @()

$localAppData = [Environment]::GetFolderPath('LocalApplicationData')
if ([string]::IsNullOrWhiteSpace($localAppData)) { $localAppData = $env:LOCALAPPDATA }

if (-not [string]::IsNullOrWhiteSpace($localAppData)) {
    $appDir = Join-Path $localAppData 'GalacticRacerHOSAS'
    if (Test-Path -LiteralPath $appDir) {
        # Gracefully close only bridge processes running from the install directory.
        $normDir = ([System.IO.Path]::GetFullPath($appDir)).TrimEnd('\') + '\'
        $targets = @()
        foreach ($name in @('GalacticRacerHOSAS', 'GalacticRacerWinMMHelper')) {
            foreach ($p in (Get-Process -Name $name -ErrorAction SilentlyContinue)) {
                $exePath = $null
                try { $exePath = $p.MainModule.FileName } catch {}
                if ($exePath -and $exePath.StartsWith($normDir, [System.StringComparison]::OrdinalIgnoreCase)) {
                    $targets += $p
                }
            }
        }
        foreach ($p in $targets) {
            try {
                if ($p.MainWindowHandle -ne [IntPtr]::Zero) { $null = $p.CloseMainWindow() }
            } catch {}
        }
        if ($targets.Count -gt 0) {
            $deadline = (Get-Date).AddSeconds(2)
            while ((Get-Date) -lt $deadline) {
                if (@($targets | Where-Object { -not $_.HasExited }).Count -eq 0) { break }
                Start-Sleep -Milliseconds 100
            }
            foreach ($p in $targets) {
                if (-not $p.HasExited) {
                    try { Stop-Process -Id $p.Id -Force -ErrorAction Stop } catch {
                        $removalWarnings += "Could not terminate PID $($p.Id): $($_.Exception.Message)"
                    }
                }
            }
            Start-Sleep -Milliseconds 150
        }

        if ($RemoveSettings) {
            $dirItem = Get-Item -LiteralPath $appDir -Force -ErrorAction SilentlyContinue
            if ($dirItem -and -not ($dirItem.Attributes -band [IO.FileAttributes]::ReparsePoint)) {
                try {
                    Remove-Item -LiteralPath $appDir -Recurse -Force -ErrorAction Stop
                } catch {
                    $removalWarnings += "Could not remove '$appDir': $($_.Exception.Message)"
                }
            } else {
                Write-Warning "Refusing to recursively remove reparse point at '$appDir'."
            }
        } else {
            # Remove only application binaries, DLLs, and bundled docs; preserve user
            # hosas_config.json and hosas_profiles.json unless -RemoveSettings is passed.
            $appFiles = @(
                'GalacticRacerHOSAS.exe',
                'GalacticRacerWinMMHelper.exe',
                'GalacticRacerHOSAS.ico',
                'ViGEmClient.dll',
                'Install-Driver.ps1',
                'LICENSE',
                'LICENSE.txt',
                'THIRD_PARTY_NOTICES.txt',
                'QUICKSTART.txt',
                'README.txt',
                'WINMM_COMPATIBILITY.txt',
                'CHANGELOG.md'
            )
            foreach ($f in $appFiles) {
                $fp = Join-Path $appDir $f
                if (Test-Path -LiteralPath $fp) {
                    try {
                        Remove-Item -LiteralPath $fp -Force -ErrorAction Stop
                    } catch {
                        $removalWarnings += "Could not delete ${f}: $($_.Exception.Message)"
                    }
                }
            }
            $remaining = @(Get-ChildItem -LiteralPath $appDir -Force -ErrorAction SilentlyContinue)
            if ($remaining.Count -eq 0) {
                try { Remove-Item -LiteralPath $appDir -Force -ErrorAction Stop } catch {}
            }
        }
        $exeStillThere = Test-Path -LiteralPath (Join-Path $appDir 'GalacticRacerHOSAS.exe')
        if ($exeStillThere) {
            Write-Warning 'GalacticRacerHOSAS.exe could not be deleted (it may still be locked). Close any running instance and retry.'
        }
    }
}

$desktop = [Environment]::GetFolderPath('Desktop')
$programs = [Environment]::GetFolderPath('Programs')
foreach ($lnkDir in @($desktop, $programs)) {
    if (-not [string]::IsNullOrWhiteSpace($lnkDir)) {
        $lnkPath = Join-Path $lnkDir 'Galactic Racer HOSAS Bridge.lnk'
        if (Test-Path -LiteralPath $lnkPath) {
            try {
                Remove-Item -LiteralPath $lnkPath -Force -ErrorAction Stop
            } catch {
                $removalWarnings += "Could not remove shortcut '$lnkPath': $($_.Exception.Message)"
            }
        }
    }
}

foreach ($w in $removalWarnings) {
    Write-Warning $w
}

if ($RemoveSettings) {
    Write-Host 'Galactic Racer HOSAS Bridge and saved settings removed. ViGEmBus was left installed because other controller apps may use it.'
} else {
    Write-Host 'Galactic Racer HOSAS Bridge removed. Your saved settings and profiles were preserved in %LOCALAPPDATA%\GalacticRacerHOSAS (pass -RemoveSettings to delete them too). ViGEmBus was left installed because other controller apps may use it.'
}
