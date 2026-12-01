# Standalone elevated helper for manual administrator ViGEmBus setup.
# Install.ps1 runs the pinned winget install inline via -EncodedCommand to avoid
# executing user-writable script files across the UAC boundary.
$ErrorActionPreference = 'Stop'
try {
    $identity = [Security.Principal.WindowsIdentity]::GetCurrent()
    $principal = New-Object Security.Principal.WindowsPrincipal($identity)
    if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        [Console]::Error.WriteLine('ViGEmBus setup requires administrator approval.')
        exit 10
    }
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
    $result = $LASTEXITCODE
    if ($result -ne 0) {
        [Console]::Error.WriteLine("ViGEmBus winget installation did not complete (exit code $result).")
        exit 12
    }
    Write-Host 'ViGEmBus package setup finished.'
    exit 0
} catch {
    [Console]::Error.WriteLine("ViGEmBus setup failed: $($_.Exception.Message)")
    exit 13
}
