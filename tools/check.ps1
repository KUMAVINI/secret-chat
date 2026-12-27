# Runs all checks at the same time: go vet, the tests including a real VPN
# connection, and the test that uses real windows, placed outside the screen.
#
# The unit tests get the same small set of Tailscale features as the app. With
# all of them, Windows asks about the firewall at every run.
$checks = [ordered]@{
    'vet'     = 'go vet ./...'
    'vet e2e' = 'go vet -tags e2e . ./e2e'
    'tests'   = 'go test -tags (go run ./tools/tags -test) ./internal/... -count=1 -timeout 120s'
    'windows' = 'go test -tags e2e ./e2e -count=1 -timeout 240s -v'
}
$jobs = foreach ($name in $checks.Keys) {
    Start-Job -Name $name -ArgumentList $PSScriptRoot, $checks[$name] -ScriptBlock {
        param($tools, $command)
        . "$tools\env.ps1"
        $watch = [Diagnostics.Stopwatch]::StartNew()
        Invoke-Expression $command
        $code = $LASTEXITCODE
        "exit code $code after $([int]$watch.Elapsed.TotalSeconds) s"
        if ($code) { throw 'failed' }
    }
}
$jobs | Wait-Job | Out-Null
$failed = 0
foreach ($job in $jobs) {
    "`n=== $($job.Name): $(if ($job.State -eq 'Completed') { 'ok' } else { $failed++; 'FAILED' })"
    Receive-Job $job -ErrorAction SilentlyContinue
}
$jobs | Remove-Job
exit $failed
