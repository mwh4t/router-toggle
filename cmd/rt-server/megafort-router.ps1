param(
    [Parameter(Position = 0)]
    [string]$Token
)

$ErrorActionPreference = 'Stop'

try {
    try { [Console]::OutputEncoding = [System.Text.Encoding]::UTF8 } catch {}
    function _u([string]$b) { [System.Text.Encoding]::UTF8.GetString([System.Convert]::FromBase64String($b)) }

    $clean = (($Token -replace '[^A-Za-z0-9-]', '').ToUpper())
    if ($clean -notmatch '^[A-Z0-9]{5}-[A-Z0-9]{5}$') {
        Write-Host (_u '0YPQutCw0LbQuCDQutC+0LQg0L/QvtC00LrQu9GO0YfQtdC90LjRjyAo0L3QsNC/0YDQuNC80LXRgDogJiAoW3NjcmlwdGJsb2NrXTo6Q3JlYXRlKChpcm0gaHR0cHM6Ly9tZWdhZm9ydC5vcmcvci5wczEpKSkgWFhYWFgtWFhYWFgp') -ForegroundColor Red
        return
    }

    $sshCmd = $null
    $foundCmd = Get-Command ssh -ErrorAction SilentlyContinue
    if ($foundCmd) {
        $sshCmd = $foundCmd.Source
    } elseif ($env:WINDIR -and (Test-Path (Join-Path $env:WINDIR 'System32\OpenSSH\ssh.exe'))) {
        $sshCmd = Join-Path $env:WINDIR 'System32\OpenSSH\ssh.exe'
    }
    if (-not $sshCmd) {
        Write-Host (_u '0L3QtSDQvdCw0LnQtNC10L0gc3NoIMK3INCy0LrQu9GO0YfQuCBPcGVuU1NIIENsaWVudCDQsiDQn9Cw0YDQsNC80LXRgtGA0LDRhSBXaW5kb3dzICjQlNC+0L/QvtC70L3QuNGC0LXQu9GM0L3Ri9C1INC60L7QvNC/0L7QvdC10L3RgtGLKQ==') -ForegroundColor Red
        return
    }

    function Test-TcpPort {
        param([string]$HostIp, [int]$Port, [int]$TimeoutMs = 700)
        $client = New-Object System.Net.Sockets.TcpClient
        try {
            $iar = $client.BeginConnect($HostIp, $Port, $null, $null)
            if ($iar.AsyncWaitHandle.WaitOne($TimeoutMs, $false)) {
                $client.EndConnect($iar)
                return $true
            }
            return $false
        } catch {
            return $false
        } finally {
            $client.Close()
        }
    }

    $gateways = @()
    try {
        $gateways = @(Get-NetRoute -DestinationPrefix '0.0.0.0/0' -ErrorAction SilentlyContinue |
            Sort-Object RouteMetric, InterfaceMetric |
            Select-Object -ExpandProperty NextHop)
    } catch {}

    $candidates = New-Object System.Collections.Generic.List[string]
    foreach ($ip in ($gateways + @('192.168.1.1', '192.168.2.1', '192.168.3.1', '192.168.0.1', '192.168.31.1', '192.168.8.1', '192.168.10.1'))) {
        if ($ip -and $ip -match '^\d{1,3}(\.\d{1,3}){3}$' -and $ip -ne '0.0.0.0' -and -not $candidates.Contains($ip)) {
            [void]$candidates.Add($ip)
        }
    }

    $foundIp = ''
    $foundPort = 0
    Write-Host (_u '0LjRidGDINGA0L7Rg9GC0LXRgCDQsiDQu9C+0LrQsNC70YzQvdC+0Lkg0YHQtdGC0LguLi4=')
    foreach ($ip in $candidates) {
        if (Test-TcpPort -HostIp $ip -Port 22) {
            $foundIp = $ip
            $foundPort = 22
            break
        }
        if (Test-TcpPort -HostIp $ip -Port 222) {
            $foundIp = $ip
            $foundPort = 222
            break
        }
    }

    if ($foundIp) {
        Write-Host ((_u '0L3QsNC50LTQtdC9INGA0L7Rg9GC0LXRgDogezB9ICjQv9C+0YDRgiB7MX0p') -f $foundIp, $foundPort)
        $answer = Read-Host (_u '0L3QsNC20LzQuCBFbnRlciDQtNC70Y8g0L/QvtC00LrQu9GO0YfQtdC90LjRjyDQuNC70Lgg0LLQstC10LTQuCDQtNGA0YPQs9C+0LkgSVAgKNC90LDQv9GA0LjQvNC10YAgMTkyLjE2OC4yLjEg0LjQu9C4IDE5Mi4xNjguMS4xOjIyMik=')
    } else {
        Write-Host (_u '0YDQvtGD0YLQtdGAINGBINC+0YLQutGA0YvRgtGL0LwgU1NIINC90LUg0L3QsNC50LTQtdC9INCw0LLRgtC+0LzQsNGC0LjRh9C10YHQutC4')
        $answer = Read-Host (_u '0LLQstC10LTQuCBJUCDRgNC+0YPRgtC10YDQsCAo0L3QsNC/0YDQuNC80LXRgCAxOTIuMTY4LjIuMSDQuNC70LggMTkyLjE2OC4xLjE6MjIyKQ==')
    }

    $targetIp = $foundIp
    $targetPort = $foundPort
    $trimmed = if ($answer) { $answer.Trim() } else { '' }
    if ($trimmed) {
        if ($trimmed -match '^(\d{1,3}(?:\.\d{1,3}){3}):(\d{1,5})$') {
            $targetIp = $Matches[1]
            $targetPort = [int]$Matches[2]
        } elseif ($trimmed -match '^\d{1,3}(?:\.\d{1,3}){3}$') {
            $targetIp = $trimmed
            if (-not $targetPort) { $targetPort = 22 }
        } else {
            Write-Host (_u '0L3QtdC60L7RgNGA0LXQutGC0L3Ri9C5IElQLdCw0LTRgNC10YEg0YDQvtGD0YLQtdGA0LA=') -ForegroundColor Red
            return
        }
    }

    if (-not $targetIp -or $targetPort -lt 1 -or $targetPort -gt 65535) {
        Write-Host (_u '0L3QtSDRg9C60LDQt9Cw0L0g0LrQvtGA0YDQtdC60YLQvdGL0LkgSVAt0LDQtNGA0LXRgSDQuNC70Lgg0L/QvtGA0YIg0YDQvtGD0YLQtdGA0LA=') -ForegroundColor Red
        return
    }

    Write-Host ((_u '0L/QvtC00LrQu9GO0YfQsNGO0YHRjCDQuiByb290QHswfSAo0L/QvtGA0YIgezF9KSDCtyDQtdGB0LvQuCDRgdC/0YDQvtGB0LjRgiDQv9Cw0YDQvtC70Ywg0YDQvtGD0YLQtdGA0LAsINCy0LLQtdC00Lgg0LXQs9C+Og==') -f $targetIp, $targetPort)
    $remoteCmd = "if wget -qO /tmp/mf.sh https://megafort.org/r 2>/dev/null || curl -fsSL https://megafort.org/r -o /tmp/mf.sh; then [ -s /tmp/mf.sh ] && sh /tmp/mf.sh $clean || { echo 'error: installer file is empty' >&2; exit 1; }; else echo 'error: failed to download installer from router' >&2; exit 1; fi"
    & $sshCmd -t -o StrictHostKeyChecking=no -o UserKnownHostsFile=NUL -o ConnectTimeout=10 -p $targetPort ("root@{0}" -f $targetIp) $remoteCmd
    return
} catch {
    Write-Host $_.Exception.Message -ForegroundColor Red
    return
}
