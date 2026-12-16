param(
    [Parameter(Position = 0)]
    [string]$Token
)

$ErrorActionPreference = 'Stop'

$clean = (($Token -replace '[^A-Za-z0-9-]', '').ToUpper())
if ($clean -notmatch '^[A-Z0-9]{5}-[A-Z0-9]{5}$') {
    Write-Host 'укажи код подключения (например: & ([scriptblock]::Create((irm https://megafort.org/r.ps1))) XXXXX-XXXXX)' -ForegroundColor Red
    exit 1
}

if (-not (Get-Command ssh -ErrorAction SilentlyContinue)) {
    Write-Host 'не найден ssh · включи OpenSSH Client в Параметрах Windows (Дополнительные компоненты)' -ForegroundColor Red
    exit 1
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
Write-Host 'ищу роутер в локальной сети...'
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
    Write-Host ("найден роутер: {0} (порт {1})" -f $foundIp, $foundPort)
    $answer = Read-Host 'нажми Enter для подключения или введи другой IP (например 192.168.2.1 или 192.168.1.1:222)'
} else {
    Write-Host 'роутер с открытым SSH не найден автоматически'
    $answer = Read-Host 'введи IP роутера (например 192.168.2.1 или 192.168.1.1:222)'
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
        Write-Host 'некорректный IP-адрес роутера' -ForegroundColor Red
        exit 1
    }
}

if (-not $targetIp -or $targetPort -lt 1 -or $targetPort -gt 65535) {
    Write-Host 'не указан корректный IP-адрес или порт роутера' -ForegroundColor Red
    exit 1
}

Write-Host ("подключаюсь к root@{0} (порт {1}) · если спросит пароль роутера, введи его:" -f $targetIp, $targetPort)
$remoteCmd = "if wget -qO /tmp/mf.sh https://megafort.org/r 2>/dev/null || curl -fsSL https://megafort.org/r -o /tmp/mf.sh; then [ -s /tmp/mf.sh ] && sh /tmp/mf.sh $clean || { echo 'ошибка: установщик скачался пустым' >&2; exit 1; }; else echo 'не удалось скачать установщик с роутера · проверь интернет на роутере' >&2; exit 1; fi"
& ssh -t -o StrictHostKeyChecking=no -o UserKnownHostsFile=NUL -o ConnectTimeout=10 -p $targetPort ("root@{0}" -f $targetIp) $remoteCmd
exit $LASTEXITCODE
