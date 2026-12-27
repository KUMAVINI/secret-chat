# Uses the Go toolchain in .tools if it is there, otherwise the one on PATH.
$root = Split-Path $PSScriptRoot
if (Test-Path "$root\.tools\go\bin\go.exe") {
    $env:Path = "$root\.tools\go\bin;$env:Path"
    $env:GOPATH = "$root\.tools\gopath"
    $env:GOCACHE = "$root\.tools\gocache"
    $env:GOTOOLCHAIN = 'local'
}
$env:CGO_ENABLED = '0'
Set-Location $root
