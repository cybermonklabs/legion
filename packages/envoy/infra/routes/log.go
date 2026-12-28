package routes

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	startMessage           = "Starting nats-server"
	hangupMessage          = `Trapped "hangup" signal`
	routesReloadedMessage  = "Reloaded: cluster routes"
	clusterReloadedMessage = "Reloaded: cluster"
	reloadedMessage        = "Reloaded server configuration"
	failedReloadMessage    = "Failed to reload server configuration: "
)

type logLine struct {
	stamped bool
	runtime time.Time
	form    bool
	pid     string
	at      time.Time
	level   string
	message string
}

var logPrefix = regexp.MustCompile(`^\[(\d+)\] (\d{4}/\d\d/\d\d \d\d:\d\d:\d\d\.\d{6}) \[([A-Z]{3})\] (.*)$`)

const logTime = "2006/01/02 15:04:05.000000"

const stampSkew = 2 * time.Second

func parseLog(body []byte) []logLine {
	var lines []logLine
	for raw := range strings.SplitSeq(string(body), "\n") {
		raw = strings.TrimRight(raw, "\r ")
		if raw == "" {
			continue
		}
		var l logLine
		stamp, rest, _ := strings.Cut(raw, " ")
		if runtime, err := time.Parse(time.RFC3339Nano, stamp); err == nil {
			l.stamped, l.runtime = true, runtime.UTC()
			if match := logPrefix.FindStringSubmatch(rest); match != nil {
				if at, err := time.ParseInLocation(logTime, match[2], time.UTC); err == nil {
					l.form, l.pid, l.at, l.level, l.message = true, match[1], at, match[3], strings.TrimRight(match[4], " ")
				}
			}
		}
		lines = append(lines, l)
	}
	return lines
}

func (l logLine) agrees() bool {
	skew := l.runtime.Sub(l.at)
	return l.form && skew < stampSkew && skew > -stampSkew
}

func (l logLine) is(level, message string) bool {
	return l.form && l.level == level && l.message == message
}

var connectionMessage = regexp.MustCompile(`^(?:\S+ - (?:cid|wid|rid|gid|lid|mid)[a-z]*:\d+|SYSTEM|JETSTREAM|ACCOUNT) - `)

func (l logLine) serversOwn() bool { return l.form && !connectionMessage.MatchString(l.message) }

var routeCreated = regexp.MustCompile(`^(\S+) - rid:(\d+) - Route connection created(?: \([^\s()]+\))?$`)

var routeAuthError = regexp.MustCompile(`^(\S+) - rid:(\d+) - authentication error(?: - .*)?$`)

var routeClosed = regexp.MustCompile(`^\S+ - rid:(\d+) - Router connection closed: (.+)$`)

const remoteTag = " - Remote: "

var credentialedURL = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s/@:]*:[^\s/@]*@`)

const (
	startSlack = time.Second
	startDelay = 10 * time.Second
)

var podLoopback = map[string]bool{"127.0.0.1": true, "::1": true}

func checkLog(ctx context.Context, r *Report, src Source, s server, ips map[string]bool, split bool, auth authState) int {
	pod := s.pod.Name
	startFinding, why := -1, ""
	if body, err := src.Log(ctx, pod); err != nil {
		r.add(pod, Unknown, "its nats container's log could not be read: %v", err)
	} else {
		lines, start, whole := serversLines(r, s, parseLog(body))
		startFinding = start
		ownLines(r, pod, lines)
		window, loaded := authorizationWindow(r, s, lines, auth)
		routeConnections(r, pod, window, ips, split)
		switch {
		case loaded:
			why = ", and a reload that changed its cluster block left it without authorization"
		case whole:
			why = ", and no reload has loaded authorization since the server started"
		}
	}
	if auth == authOff {
		r.add(pod, Unknown, "authorization is not in force: its route port's INFO has no auth_required%s; apply authorization, then check again", why)
	}
	return startFinding
}

func serversLines(r *Report, s server, lines []logLine) ([]logLine, int, bool) {
	pod := s.pod.Name
	unstamped := 0
	for _, l := range lines {
		if !l.stamped {
			unstamped++
		}
	}
	if unstamped > 0 {
		r.add(pod, Unknown, "%d of its log's %d line(s) carry no time of the container runtime's, so which lines its server wrote cannot be told; "+
			"read the log as kubectl logs --timestamps gives it", unstamped, len(lines))
		return nil, -1, false
	}
	startPID, startFinding := "", -1
	switch {
	case len(lines) == 0 || !lines[0].is("INF", startMessage) || !lines[0].agrees():
		startFinding = len(r.Findings)
		r.add(pod, PasswordRead, "its log does not begin with the server's start line, %q as nats-server's logger writes it at the time the "+
			"container runtime read it, so the lines since the env roll may be gone (the API server returns only the newest log file, which the "+
			"kubelet rotates)", "[INF] "+startMessage)
	case lines[0].runtime.Before(s.pod.StartedAt.Add(-startSlack)) || lines[0].runtime.After(s.pod.StartedAt.Add(startDelay)):
		startFinding = len(r.Findings)
		r.add(pod, PasswordRead, "its log's first line, the server's start line, was read by the container runtime at %s, and its container "+
			"started at %s, so it is no start line of that container and the lines since the env roll may be gone",
			lines[0].runtime.Format(time.RFC3339Nano), s.pod.StartedAt.UTC().Format(time.RFC3339))
	default:
		startPID = lines[0].pid
	}
	var own []logLine
	forged := 0
	for i, l := range lines {
		switch {
		case !l.form:
		case l.agrees() && (startPID == "" || l.pid == startPID):
			own = append(own, l)
		case i > 0:
			forged++
		}
	}
	if forged > 0 {
		r.add(pod, Unknown, "its log holds %d line(s) in nats-server's form that its server did not write when they say: their process id is "+
			"not the start line's, or their time is %s or more from the time the container runtime read them. A route peer writes such lines "+
			"through its server name, which nats-server prints unquoted when the route closes (client.go:2125), and the auth service through "+
			"its error text (auth_callout.go:460); the check reads none of them, and cannot clear the log", forged, stampSkew)
	}
	return own, startFinding, startPID != ""
}

func ownLines(r *Report, pod string, lines []logLine) {
	failed, credentialed := 0, 0
	for _, l := range lines {
		if !l.serversOwn() {
			continue
		}
		if l.level == "ERR" && strings.HasPrefix(l.message, failedReloadMessage) {
			failed++
		}
		if l.level == "INF" && credentialedURL.MatchString(l.message) {
			credentialed++
		}
	}
	if failed > 0 {
		r.add(pod, PasswordRead, "its log holds %d failed reload(s) (%q), and a failed load's error line can hold the route password whole, "+
			"as it does for a password outside the minter's rule", failed, "[ERR] "+strings.TrimSuffix(failedReloadMessage, ": "))
	}
	if credentialed > 0 {
		r.add(pod, PasswordRead, "its log holds %d line(s) the server wrote with a URL that carries a user and a password, as a rollback's "+
			"\"Removed route\" lines carry the route password", credentialed)
	}
}

func authorizationWindow(r *Report, s server, lines []logLine, auth authState) ([]logLine, bool) {
	pod := s.pod.Name
	at := slices.IndexFunc(lines, func(l logLine) bool { return l.is("INF", clusterReloadedMessage) })
	if at < 0 {
		if auth != authOff && len(lines) > 0 {
			r.add(pod, Unknown, "its log, in the lines its server wrote, holds no %q, the line of the reload that loaded authorization, though "+
				"its route port's INFO does not show authorization off; the record's container loaded authorization by a reload, so that line "+
				"was lost or the reload has not reached the pod, and no route connection is judged as after authorization", "[INF] "+clusterReloadedMessage)
		}
		return nil, false
	}
	if !slices.ContainsFunc(lines[at:], func(l logLine) bool {
		return l.is("INF", reloadedMessage) || (l.level == "INF" && strings.HasPrefix(l.message, reloadedMessage+" ("))
	}) {
		r.add(pod, Unknown, "the reload that changed its cluster block has logged no %q", "[INF] "+reloadedMessage)
	}
	loadedAt := lines[at].runtime
	if loadedAt.Before(s.pod.StartedAt.Add(startDelay)) {
		r.add(pod, Unknown, "the container runtime read the line of the reload that loaded authorization, %q, at %s, within %s of its container's "+
			"start at %s, and a start line a process writes in that span through a route's name passes the start line rule, so the log cannot "+
			"be cleared; apply authorization more than %s after a pod starts", "[INF] "+clusterReloadedMessage, loadedAt.Format(time.RFC3339Nano),
			startDelay, s.pod.StartedAt.UTC().Format(time.RFC3339), startDelay)
	}
	hangup := -1
	if routes := slices.IndexFunc(lines[:at], func(l logLine) bool { return l.is("INF", routesReloadedMessage) }); routes >= 0 {
		if i := slices.IndexFunc(lines[routes:at], func(l logLine) bool { return l.is("INF", hangupMessage) }); i >= 0 {
			hangup = routes + i
		}
	}
	if hangup < 0 {
		r.add(pod, Unknown, "its log, in the lines its server wrote, holds no %q after the routes stage's %q and before %q: the reload that loaded "+
			"authorization publishes the new options after its hangup and before that line, at a time no line shows (reload.go:2163), so no "+
			"route connection can be placed after the password came into use", "[INF] "+hangupMessage, "[INF] "+routesReloadedMessage,
			"[INF] "+clusterReloadedMessage)
		return nil, true
	}
	return lines[hangup:], true
}

type routeConnection struct {
	formed  int
	refused int
	unnamed int
	open    int
}

func routeConnections(r *Report, pod string, window []logLine, ips map[string]bool, split bool) {
	refused, named, unnamed := map[string]bool{}, map[string]bool{}, map[string]bool{}
	logins := map[string]int{}
	var loginOrder []string
	for _, l := range window {
		switch l.level {
		case "ERR":
			match := routeAuthError.FindStringSubmatch(l.message)
			if match == nil {
				continue
			}
			refused[match[2]] = true
			if host, _, err := net.SplitHostPort(match[1]); err == nil && ips[host] {
				if logins[host] == 0 {
					loginOrder = append(loginOrder, host)
				}
				logins[host]++
			}
		case "INF":
			match := routeClosed.FindStringSubmatch(l.message)
			if match == nil {
				continue
			}
			if strings.Contains(match[2], remoteTag) {
				named[match[1]] = true
			} else {
				unnamed[match[1]] = true
			}
		}
	}
	counts := map[string]*routeConnection{}
	var order []string
	for _, l := range window {
		if l.level != "INF" {
			continue
		}
		match := routeCreated.FindStringSubmatch(l.message)
		if match == nil {
			continue
		}
		host, _, err := net.SplitHostPort(match[1])
		if err != nil {
			r.add(pod, Unknown, "its log names a route connection with %q, which is no host and port", match[1])
			continue
		}
		if ips[host] || podLoopback[host] {
			continue
		}
		c := counts[host]
		if c == nil {
			c = &routeConnection{}
			counts[host] = c
			order = append(order, host)
		}
		switch rid := match[2]; {
		case named[rid]:
			c.formed++
		case refused[rid]:
			c.refused++
		case unnamed[rid]:
			c.unnamed++
		default:
			c.open++
		}
	}
	for _, host := range order {
		if c := counts[host]; c.formed > 0 {
			r.add(pod, PasswordRead, "its log names %d route connection(s) with %q since it loaded authorization, and %q is no pod of the hub: "+
				"each formed a route, its close line naming the server its peer named", c.formed, host, host)
		}
	}
	for _, host := range order {
		if c := counts[host]; c.refused+c.unnamed > 0 {
			r.add(pod, Unknown, "its log names %d route connection(s) with %q since it loaded authorization whose peer named no server (%d whose login "+
				"the route credential refused, %d whose close line names no server), and %q is no pod of the hub: such a connection can still have "+
				"carried the password, since on one the hub opened it sent the password before the peer named itself (route.go:2087-2094), and a "+
				"peer can name itself with an empty name, which the close line does not show; and the log does not say which side opened it, so the "+
				"check neither condemns nor clears %q. Find what ran there, and treat the password as read unless it is accounted for",
				c.refused+c.unnamed, host, c.refused, c.unnamed, host, host)
		}
	}
	for _, host := range order {
		if c := counts[host]; c.open > 0 {
			r.add(pod, Unknown, "its log names %d route connection(s) with %q since it loaded authorization that were still open when the log was "+
				"read, with no login refused and no close line, and %q is no pod of the hub: nats-server logs a route connection as it accepts it, "+
				"before any login (route.go:2104), so any process that reaches the route port can hold one open while the log is read, and one "+
				"that held a route when /routez was read is named there. The server closes an accepted connection that logs in to no route at the "+
				"cluster's auth timeout (route.go:2070-2073): check again", c.open, host, host)
		}
	}
	if split && len(loginOrder) > 0 {
		var from []string
		for _, host := range loginOrder {
			from = append(from, fmt.Sprintf("%d from %s", logins[host], host))
		}
		r.add(pod, Unknown, "the hub's servers do not hold one route password: its routes do not reach all its peers, and its log names failed route "+
			"logins from pod IPs since it loaded authorization (%s); bring every pod to one password from the env stage (docs/nats-hub.md, Route authorization)",
			strings.Join(from, ", "))
	}
}
