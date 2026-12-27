# Builds dist\SecretChat.exe.
$ErrorActionPreference = 'Stop'
. "$PSScriptRoot\tools\env.ps1"

$tags = go run ./tools/tags
if ($LASTEXITCODE) { exit 1 }

# -trimpath keeps the folder names of this PC out of the program.
go build -trimpath -tags $tags -ldflags '-s -w -H windowsgui' -o dist\SecretChat.exe .
if ($LASTEXITCODE) { exit 1 }

$exe = Get-Item dist\SecretChat.exe
"{0}  {1:N1} MB  SHA-256 {2}" -f $exe.FullName, ($exe.Length / 1MB), (Get-FileHash $exe).Hash
