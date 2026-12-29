package gcp

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
)

type tailnetServicePaths struct {
	mount string
}

func (p tailnetServicePaths) stateDir() string { return p.mount + "/tailscale" }

func (p tailnetServicePaths) socket() string { return p.mount + "/tailscaled.sock" }

func (p tailnetServicePaths) ready() string { return p.mount + "/service-ready" }

func (p tailnetServicePaths) draining() string { return p.mount + "/draining" }

func (p tailnetServicePaths) nodeID() string { return p.mount + "/node-id" }

func (p tailnetServicePaths) advertiseFlag() string { return p.mount + "/advertise-service" }

type tailnetServiceHost struct {
	paths                     tailnetServicePaths
	name                      string
	authKeySecret, authKeyKey string
	identity                  *TailnetIdentityArgs
	tags                      []string
	serveConfig               string
	localAddrPort             string
	socks5Server              string
	graceSeconds              int
	certificate               string
	stuckSeconds              int
}

func tailnetServiceName(name string) string { return "svc:" + name }

func (h tailnetServiceHost) service() string { return tailnetServiceName(h.name) }

func (h tailnetServiceHost) localAddr() string {
	if h.localAddrPort == "" {
		return tailnetLocalAddrPort
	}
	return h.localAddrPort
}

const tailnetLocalAddrPort = "127.0.0.1:9002"

func tailnetServiceEnv(h tailnetServiceHost) corev1.EnvVarArray {
	value := func(name, v string) corev1.EnvVarArgs {
		return corev1.EnvVarArgs{Name: pulumi.String(name), Value: pulumi.String(v)}
	}
	env := make(corev1.EnvVarArray, 0, 16)
	if h.identity != nil {
		env = append(env,
			value("TS_CLIENT_ID", h.identity.ClientID+"?ephemeral=true&preauthorized=true"),
			value("TS_AUDIENCE", h.identity.Audience),
		)
	} else {
		env = append(env, corev1.EnvVarArgs{Name: pulumi.String("TS_AUTHKEY"), ValueFrom: &corev1.EnvVarSourceArgs{
			SecretKeyRef: &corev1.SecretKeySelectorArgs{Name: pulumi.String(h.authKeySecret), Key: pulumi.String(h.authKeyKey)},
		}})
	}
	env = append(env,
		value("TS_AUTH_ONCE", "true"),
		value("TS_USERSPACE", "true"),
		value("TS_STATE_DIR", h.paths.stateDir()),
		value("TS_LOGS_DIR", h.paths.stateDir()),
		value("TS_KUBE_SECRET", ""),
		value("TS_ACCEPT_DNS", "false"),
		corev1.EnvVarArgs{Name: pulumi.String("TS_HOSTNAME"), ValueFrom: &corev1.EnvVarSourceArgs{
			FieldRef: &corev1.ObjectFieldSelectorArgs{FieldPath: pulumi.String("metadata.name")},
		}},
		value("TS_EXTRA_ARGS", "--advertise-tags="+strings.Join(h.tags, ",")),
		value("TS_SERVE_CONFIG", h.serveConfig),
		value("TS_EXPERIMENTAL_SERVICE_AUTO_ADVERTISEMENT", "false"),
		value("TS_ENABLE_HEALTH_CHECK", "true"),
		value("TS_LOCAL_ADDR_PORT", h.localAddr()),
		value("TS_SOCKET", h.paths.socket()),
	)
	if h.socks5Server != "" {
		env = append(env, value("TS_SOCKS5_SERVER", h.socks5Server))
	}
	return env
}

type tailnetTCPForward struct {
	port   uint16
	target string
}

type (
	tailnetServeConfig struct {
		Services map[string]tailnetServeService `json:"Services"`
	}
	tailnetServeService struct {
		TCP map[string]tailnetServePort `json:"TCP,omitempty"`
		Web map[string]tailnetServeWeb  `json:"Web,omitempty"`
	}
	tailnetServePort struct {
		HTTPS      bool   `json:"HTTPS,omitempty"`
		TCPForward string `json:"TCPForward,omitempty"`
	}
	tailnetServeWeb struct {
		Handlers map[string]tailnetServeHandler `json:"Handlers"`
	}
	tailnetServeHandler struct {
		Proxy string `json:"Proxy"`
	}
)

func tailnetServeHTTPS(name, tailnetDNSName, proxy string) string {
	return tailnetServeJSON(name, tailnetServeService{
		TCP: map[string]tailnetServePort{"443": {HTTPS: true}},
		Web: map[string]tailnetServeWeb{core.TailnetHostName(name, tailnetDNSName) + ":443": {
			Handlers: map[string]tailnetServeHandler{"/": {Proxy: proxy}},
		}},
	})
}

func tailnetServeTCP(name string, forwards []tailnetTCPForward) string {
	ports := make(map[string]tailnetServePort, len(forwards))
	for _, f := range forwards {
		ports[strconv.Itoa(int(f.port))] = tailnetServePort{TCPForward: f.target}
	}
	return tailnetServeJSON(name, tailnetServeService{TCP: ports})
}

func tailnetServeJSON(name string, service tailnetServeService) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(tailnetServeConfig{Services: map[string]tailnetServeService{tailnetServiceName(name): service}})
	return strings.TrimSuffix(b.String(), "\n")
}

const (
	tailnetAdvertiseStuckSeconds    = 120
	tailnetAdvertiseStuckMaxSeconds = 960
	tailnetDrainPauseSeconds        = 15
)

const tailnetCertOrderAttempts = 6

const tailnetAdvertiserPeriodSeconds = 5

func tailnetAdvertiserScript(h tailnetServiceHost) string {
	flag := ""
	if h.certificate != "" {
		flag = h.paths.advertiseFlag()
	}
	vars := []struct {
		name, value string
	}{
		{"socket", h.paths.socket()},
		{"ready_file", h.paths.ready()},
		{"draining_file", h.paths.draining()},
		{"node_file", h.paths.nodeID()},
		{"flag_file", flag},
		{"service", h.service()},
		{"certificate", h.certificate},
		{"grace", strconv.Itoa(h.graceSeconds)},
		{"stuck_first", strconv.Itoa(cmp.Or(h.stuckSeconds, tailnetAdvertiseStuckSeconds))},
		{"stuck_max", strconv.Itoa(tailnetAdvertiseStuckMaxSeconds)},
		{"pause", strconv.Itoa(tailnetDrainPauseSeconds)},
		{"attempts", strconv.Itoa(tailnetCertOrderAttempts)},
		{"period", strconv.Itoa(tailnetAdvertiserPeriodSeconds)},
	}
	var b strings.Builder
	for _, v := range vars {
		fmt.Fprintf(&b, "%s=%s\n", v.name, core.ShellQuote(v.value))
	}
	return b.String() + tailnetAdvertiserBody
}

const tailnetAdvertiserBody = `set -u
trap 'exit 0' TERM
nap() { sleep "$1" & wait "$!"; }
at() { date -u +%Y-%m-%dT%H:%M:%SZ; }
now() { date -u +%s; }
log() { echo "$(at) $1 | $2 | $3"; }
ts() { tailscale --socket="$socket" "$@"; }
err=${TMPDIR:-/tmp}/tailnet-advertiser.err
# follow sets id to Self.ID and st to the status it read, and keeps the node id file on id. It
# fails, and writes nothing, while tailscaled does not answer as a logged-in node, or names an id
# that is not alphanumeric, as no StableNodeID is.
follow() {
  id=
  st=$(ts status --json --peers=false 2>/dev/null) || return 1
  printf '%s\n' "$st" | grep -q '^[[:space:]]*"BackendState": "Running",*$' || return 1
  id=$(printf '%s\n' "$st" | sed -n 's/^[[:space:]]*"ID": "\([^"]*\)",*$/\1/p' | head -n 1)
  case "$id" in
    '') return 1 ;;
    *[!A-Za-z0-9]*) log "node id" "tailscale status --json --peers=false" "$id is not alphanumeric: not written"; id=; return 1 ;;
  esac
  was=$(cat "$node_file" 2>/dev/null)
  if [ "$id" != "$was" ]; then
    printf '%s\n' "$id" >"$node_file.tmp" && mv "$node_file.tmp" "$node_file"
    log "node id" "tailscale status --json --peers=false" "$id, was ${was:-none}: written to $node_file"
  fi
}
# draining: the draining file names this cycle's node and is younger than the grace period. One
# older than that is from a termination that is over (the kubelet has killed the container whose
# preStop hook wrote it), and is removed: else a tailscale container that came back as the same
# node, after a logout that failed, would never be advertised again. A time that is not a number
# counts as over.
draining() {
  [ -e "$draining_file" ] && read -r drained began _ <"$draining_file" || return 1
  case "$began" in ''|*[!0-9]*) began=0 ;; esac
  if [ $(($(now) - began)) -gt "$grace" ]; then
    rm -f "$draining_file"
    log "service advertisement" "rm -f $draining_file" "the preStop hook's drain of node ${drained:-none}, begun at $began, is more than ${grace}s old: over"
    return 1
  fi
  [ "$drained" = "$node" ]
}
# may: no preStop hook drains this cycle's node and, with an advertise gate, its flag names it.
may() {
  if [ -n "$flag_file" ]; then
    [ -e "$flag_file" ] && read -r flagged _ <"$flag_file" && [ "$flagged" = "$node" ] || return 1
  fi
  ! draining
}
# still: tailscaled still runs as this cycle's node, and it may advertise.
still() { follow && [ "$id" = "$node" ] && may; }
advertising() { ts debug prefs 2>/dev/null | grep -q "\"$service\""; }
# approved: the status follow last read lists the Service in the self node's service-host
# capability.
approved() {
  printf '%s\n' "$st" | awk -v want="\"$service\": [" '
    !inside && /^ *"service-host": \[$/ { inside = 1; match($0, /^ */); indent = RLENGTH; next }
    inside {
      match($0, /^ */)
      if (RLENGTH <= indent) { inside = 0; next }
      if (index(substr($0, RLENGTH + 1), want) == 1) found = 1
    }
    END { exit !found }'
}
# unstick drains the Service and advertises it again once the node has been advertised and
# unapproved for more than stuck seconds, doubling stuck up to stuck_max. It returns 1 when the
# cycle must start again: the node changed or may no longer advertise during the pause, or the new
# advertisement failed.
unstick() {
  waited=$(($(now) - since))
  [ "$waited" -gt "$stuck" ] || return 0
  recoveries=$((recoveries + 1))
  stuck=$((stuck * 2))
  [ "$stuck" -le "$stuck_max" ] || stuck=$stuck_max
  recovery="recovery $recoveries: not approved ${waited}s after advertising"
  if ! ts serve drain "$service" >/dev/null 2>"$err"; then
    log "service advertisement" "tailscale serve drain $service" "$recovery: the drain failed: $(tr '\n' ' ' <"$err"); next recovery after ${stuck}s"
    return 0
  fi
  nap "$pause"
  still || return 1
  if ! ts serve advertise "$service" >/dev/null 2>"$err"; then
    log "service advertisement" "tailscale serve drain $service; sleep $pause; tailscale serve advertise $service" "$recovery: drained, and the advertisement failed: $(tr '\n' ' ' <"$err"); advertising again"
    return 1
  fi
  since=$(now)
  log "service advertisement" "tailscale serve drain $service; sleep $pause; tailscale serve advertise $service" "$recovery: drained and advertised again; next recovery after ${stuck}s"
}
orders=0
while :; do
  rm -f "$ready_file"
  until follow; do nap "$period"; done
  node=$id
  until may; do
    nap "$period"
    follow && [ "$id" = "$node" ] || continue 2
  done
  [ -z "$flag_file" ] || log "service advertisement" "cat $flag_file" "$(cat "$flag_file")"
  until ts serve advertise "$service" >/dev/null 2>"$err"; do
    log "service advertisement" "tailscale serve advertise $service" "failed: $(tr '\n' ' ' <"$err"); again in 10s"
    nap 10
    still || continue 2
  done
  log "service advertisement" "tailscale serve advertise $service" "advertised as node $node"
  since=$(now)
  stuck=$stuck_first
  recoveries=0
  held=
  while :; do
    if ! follow; then gone="tailscaled answers as no logged-in node"; break
    elif [ "$id" != "$node" ]; then gone="tailscaled is node $id now, not $node"; break
    elif ! may; then gone="node $node may not advertise: a preStop hook drains it${flag_file:+, or the advertise flag does not name it}"; break
    fi
    if ! advertising; then gone="node $node no longer advertises $service"; break; fi
    if ! approved; then
      if [ -e "$ready_file" ]; then
        rm -f "$ready_file"
        log "readiness" "rm -f $ready_file" "node $node is no longer approved to host $service: not ready"
      fi
      if ! unstick; then gone="node $node changed, may no longer advertise, or was not advertised again during a recovery"; break; fi
      nap "$period"
      continue
    fi
    if [ -n "$certificate" ] && [ "$held" != "$node" ]; then
      if ts cert --cert-file=- --key-file=- "$certificate" >/dev/null 2>"$err"; then
        held=$node
        log "service certificate" "tailscale cert $certificate" "in tailscaled's cache"
      else
        why=$(tr '\n' ' ' <"$err")
        if grep -q 'invalid domain' "$err"; then
          backoff=30
        else
          orders=$((orders + 1))
          if [ "$orders" -ge "$attempts" ]; then
            ts serve drain "$service" >/dev/null 2>&1
            log "service certificate" "tailscale cert $certificate" "$orders orders failed, the last: $why; no more from this pod: $service drained, not ready"
            while nap 30; do follow; done
          fi
          backoff=$((60 * orders + ${RANDOM:-0} % 30))
        fi
        log "service certificate" "tailscale cert $certificate" "not yet: $why; again in ${backoff}s"
        nap "$backoff"
        continue
      fi
    fi
    if [ ! -e "$ready_file" ]; then
      printf '%s\n' "$node" >"$ready_file.tmp" && mv "$ready_file.tmp" "$ready_file"
      log "readiness" "write $ready_file" "node $node is approved to host $service${certificate:+ and tailscaled holds its certificate}: ready"
    fi
    nap "$period"
  done
  rm -f "$ready_file"
  log "readiness" "rm -f $ready_file" "$gone: not ready; advertising again once the node may"
done
`

const (
	tailnetPreStopDrainSeconds          = 5
	tailnetPreStopWaitSeconds           = 20
	tailnetPreStopLogoutSeconds         = 5
	tailnetContainerbootShutdownSeconds = 25
	tailnetPreStopSeconds               = tailnetPreStopDrainSeconds + tailnetPreStopWaitSeconds + tailnetPreStopLogoutSeconds
	tailnetShutdownSeconds              = tailnetPreStopSeconds + tailnetContainerbootShutdownSeconds
)

func tailnetPreStopScript(h tailnetServiceHost) string {
	q := core.ShellQuote
	socket, draining := q("--socket="+h.paths.socket()), q(h.paths.draining())
	return fmt.Sprintf(`read -r id _ 2>/dev/null <%[1]s && printf '%%s %%s\n' "$id" "$(date -u +%%s)" >%[2]s.tmp && mv %[2]s.tmp %[2]s; rm -f %[3]s
timeout %[4]d tailscale %[5]s serve drain %[6]s
sleep %[7]d
timeout %[8]d tailscale %[5]s logout
`, q(h.paths.nodeID()), draining, q(h.paths.ready()), tailnetPreStopDrainSeconds, socket, q(h.service()),
		tailnetPreStopWaitSeconds, tailnetPreStopLogoutSeconds)
}

func tailnetPreStop(h tailnetServiceHost) *corev1.LifecycleArgs {
	return &corev1.LifecycleArgs{PreStop: &corev1.LifecycleHandlerArgs{Exec: &corev1.ExecActionArgs{
		Command: pulumi.StringArray{pulumi.String("/bin/sh"), pulumi.String("-c"), pulumi.String(tailnetPreStopScript(h))},
	}}}
}

func tailnetServiceStartup(h tailnetServiceHost) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{
		Exec: &corev1.ExecActionArgs{Command: pulumi.StringArray{
			pulumi.String("wget"), pulumi.String("-qO-"), pulumi.String("http://" + h.localAddr() + "/healthz"),
		}},
		PeriodSeconds:    pulumi.Int(5),
		FailureThreshold: pulumi.Int(36),
	}
}

func tailnetServiceReadiness(h tailnetServiceHost) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{
		Exec: &corev1.ExecActionArgs{Command: pulumi.StringArray{
			pulumi.String("/bin/sh"), pulumi.String("-c"), pulumi.String("test -e " + core.ShellQuote(h.paths.ready())),
		}},
		PeriodSeconds:    pulumi.Int(5),
		FailureThreshold: pulumi.Int(1),
	}
}

func tailnetServiceLiveness(h tailnetServiceHost) *corev1.ProbeArgs {
	return &corev1.ProbeArgs{
		Exec: &corev1.ExecActionArgs{Command: pulumi.StringArray{
			pulumi.String("tailscale"), pulumi.String("--socket=" + h.paths.socket()), pulumi.String("version"), pulumi.String("--daemon"),
		}},
		PeriodSeconds:    pulumi.Int(10),
		TimeoutSeconds:   pulumi.Int(5),
		FailureThreshold: pulumi.Int(6),
	}
}

func restrictedPodSecurity(uid int) *corev1.PodSecurityContextArgs {
	return &corev1.PodSecurityContextArgs{
		RunAsUser:      pulumi.Int(uid),
		RunAsGroup:     pulumi.Int(uid),
		RunAsNonRoot:   pulumi.Bool(true),
		SeccompProfile: &corev1.SeccompProfileArgs{Type: pulumi.String("RuntimeDefault")},
	}
}

func restrictedContainerSecurity() *corev1.SecurityContextArgs {
	return &corev1.SecurityContextArgs{
		AllowPrivilegeEscalation: pulumi.Bool(false),
		Capabilities:             &corev1.CapabilitiesArgs{Drop: pulumi.StringArray{pulumi.String("ALL")}},
	}
}
