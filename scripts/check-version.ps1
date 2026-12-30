param(
    [string]$Version = "test",
    [string]$Commit = "test-commit",
    [string]$BuildDate = "2026-12-30T00:00:00Z"
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root
$temp = Join-Path ([System.IO.Path]::GetTempPath()) ("loadbear-version-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $temp -Force | Out-Null
try {
    $binary = Join-Path $temp "loadbear.exe"
    $ldflags = "-s -w -X github.com/weaztoven/loadbear/internal/version.Version=$Version -X github.com/weaztoven/loadbear/internal/version.Commit=$Commit -X github.com/weaztoven/loadbear/internal/version.BuildDate=$BuildDate"
    & go build -trimpath -ldflags $ldflags -o $binary ./cmd/loadbear
    if ($LASTEXITCODE -ne 0) { throw "go build failed" }
    $output = & $binary --version
    foreach ($expected in @($Version, $Commit, $BuildDate)) {
        if (-not $output.Contains($expected)) {
            throw "version output '$output' missing '$expected'"
        }
    }
    Write-Output $output
} finally {
    Remove-Item -LiteralPath $temp -Recurse -Force -ErrorAction SilentlyContinue
}
