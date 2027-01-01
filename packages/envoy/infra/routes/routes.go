package routes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
)

type Verdict int

const (
	Clean        Verdict = 0
	PasswordRead Verdict = 1
	Unknown      Verdict = 2
)

func (v Verdict) String() string {
	switch v {
	case Clean:
		return "clean"
	case PasswordRead:
		return "password read"
	default:
		return "unknown"
	}
}

type Pod struct {
	Name         string
	UID          string
	IP           string
	Ready        bool
	Updated      bool
	RouteEnv     bool
	RestartCount int32
	StartedAt    time.Time
}

type Source interface {
	Cluster(ctx context.Context) (Cluster, error)
	Volumes(ctx context.Context) ([]string, error)
	Pods(ctx context.Context) ([]Pod, error)
	Monitor(ctx context.Context, pod, path string) ([]byte, error)
	Log(ctx context.Context, pod string) ([]byte, error)
	RouteExchange(ctx context.Context, pod string, send []byte) (info, answer []byte, err error)
	Close() error
}

type Cluster struct {
	Context string   `json:"context"`
	Server  string   `json:"server"`
	CA      []string `json:"caCertificates"`
}

func sameCluster(recorded, read Cluster) error {
	if len(recorded.CA) > 0 && len(read.CA) > 0 {
		if slices.ContainsFunc(recorded.CA, func(c string) bool { return slices.Contains(read.CA, c) }) {
			return nil
		}
		return fmt.Errorf("is the record of a cluster whose CA certificates have the SHA-256 %s; the cluster read now through context %q at %q "+
			"has %s, and they share none, so it is another cluster", strings.Join(recorded.CA, ", "), read.Context, read.Server, strings.Join(read.CA, ", "))
	}
	if recorded.Context == read.Context && recorded.Server == read.Server {
		return nil
	}
	return fmt.Errorf("is the record taken through context %q of the cluster at %q, not through context %q of the cluster at %q, and with no CA "+
		"certificate on one side or both the cluster is told by its context and server", recorded.Context, recorded.Server, read.Context, read.Server)
}

func refuseRestartedByStages(ctx context.Context, src Source, target Target) error {
	volumes, err := src.Volumes(ctx)
	if err != nil {
		return fmt.Errorf("the volumes of the StatefulSet %s/%s could not be read: %w", target.Namespace, target.StatefulSet, err)
	}
	if !slices.Contains(volumes, hubfile.OwnVolume) {
		return nil
	}
	return fmt.Errorf("the StatefulSet %s/%s has the volume %q, so its servers take each change of their file by a restart: each stage of "+
		"routeAuthorization restarts every server, its log begins anew, and a record taken at env cannot be compared with it. Neither record nor "+
		"check can judge such a hub, and this refusal says nothing of its route password (docs/nats-hub.md, Route authorization)",
		target.Namespace, target.StatefulSet, hubfile.OwnVolume)
}

type Record struct {
	Namespace   string      `json:"namespace"`
	StatefulSet string      `json:"statefulSet"`
	Cluster     Cluster     `json:"cluster"`
	RecordedAt  time.Time   `json:"recordedAt"`
	Pods        []PodRecord `json:"pods"`
}

type PodRecord struct {
	Name         string    `json:"name"`
	UID          string    `json:"uid"`
	RestartCount int32     `json:"restartCount"`
	StartedAt    time.Time `json:"startedAt"`
}

func Take(ctx context.Context, src Source, namespace, statefulSet string, now time.Time) (Record, error) {
	pods, err := src.Pods(ctx)
	if err != nil {
		return Record{}, fmt.Errorf("read the pods: %w", err)
	}
	if len(pods) == 0 {
		return Record{}, fmt.Errorf("the StatefulSet %s/%s has no pods", namespace, statefulSet)
	}
	var notReady, notUpdated, noRouteEnv []string
	rec := Record{Namespace: namespace, StatefulSet: statefulSet, RecordedAt: now.UTC()}
	for _, p := range pods {
		if !p.Ready || p.UID == "" || p.StartedAt.IsZero() {
			notReady = append(notReady, p.Name)
			continue
		}
		if !p.Updated {
			notUpdated = append(notUpdated, p.Name)
		}
		if !p.RouteEnv {
			noRouteEnv = append(noRouteEnv, p.Name)
		}
		rec.Pods = append(rec.Pods, PodRecord{Name: p.Name, UID: p.UID, RestartCount: p.RestartCount, StartedAt: p.StartedAt.UTC()})
	}
	if len(notReady) > 0 {
		return Record{}, fmt.Errorf("%s not Ready with a running nats container; record once the env stage's roll has finished on every pod",
			strings.Join(notReady, ", "))
	}
	if len(notUpdated) > 0 {
		return Record{}, fmt.Errorf("%s not on the update revision of a finished roll of the StatefulSet; record once the env stage's roll has "+
			"finished on every pod", strings.Join(notUpdated, ", "))
	}
	if len(noRouteEnv) > 0 {
		return Record{}, fmt.Errorf("%s has no route variables in its nats container: apply routeAuthorization's env stage, then record once its "+
			"roll has finished on every pod", strings.Join(noRouteEnv, ", "))
	}
	var authorized, unread []string
	for _, p := range pods {
		required, err := routePortAuthRequired(ctx, src, p.Name)
		if err != nil {
			unread = append(unread, fmt.Sprintf("%s (%v)", p.Name, err))
			continue
		}
		if required {
			authorized = append(authorized, p.Name)
		}
	}
	if len(unread) > 0 {
		return Record{}, fmt.Errorf("whether authorization is in force is not known on %s; record at env, before routes and authorization",
			strings.Join(unread, ", "))
	}
	if len(authorized) > 0 {
		return Record{}, fmt.Errorf("authorization is already in force on %s (its route port's INFO has auth_required): a record taken now can follow a "+
			"restart whose log holds none of the routes opened at env or routes; record at env, before routes and authorization, as a rotation does",
			strings.Join(authorized, ", "))
	}
	slices.SortFunc(rec.Pods, func(a, b PodRecord) int { return strings.Compare(a.Name, b.Name) })
	return rec, nil
}

type Finding struct {
	Pod     string
	Verdict Verdict
	Detail  string
}

func (f Finding) String() string {
	who := f.Pod
	if who == "" {
		who = "the hub"
	}
	return fmt.Sprintf("%s: %s: %s", who, f.Verdict, f.Detail)
}

type Report struct {
	Findings []Finding
}

func (r *Report) add(pod string, verdict Verdict, format string, args ...any) {
	r.Findings = append(r.Findings, Finding{Pod: pod, Verdict: verdict, Detail: fmt.Sprintf(format, args...)})
}

func (r Report) Verdict() Verdict {
	verdict := Clean
	for _, f := range r.Findings {
		if f.Verdict == PasswordRead {
			return PasswordRead
		}
		if f.Verdict == Unknown {
			verdict = Unknown
		}
	}
	return verdict
}

type Route struct {
	RemoteID   string `json:"remote_id"`
	RemoteName string `json:"remote_name"`
	IP         string `json:"ip"`
	Port       int    `json:"port"`
}

type Routez struct {
	ServerID string  `json:"server_id"`
	Routes   []Route `json:"routes"`
}

func ParseRoutez(body []byte) (Routez, error) {
	var routez Routez
	if err := json.Unmarshal(body, &routez); err != nil {
		return Routez{}, fmt.Errorf("decode /routez: %w", err)
	}
	return routez, nil
}

func serverID(ctx context.Context, src Source, pod string) (string, error) {
	body, err := src.Monitor(ctx, pod, "/varz")
	if err != nil {
		return "", err
	}
	var varz struct {
		ID string `json:"server_id"`
	}
	if err := json.Unmarshal(body, &varz); err != nil {
		return "", fmt.Errorf("decode /varz: %w", err)
	}
	if varz.ID == "" {
		return "", fmt.Errorf("/varz names no server_id")
	}
	return varz.ID, nil
}

type authState int

const (
	authUnread authState = iota
	authOff
	authOn
)

type server struct {
	pod Pod
	id  string
}

func Check(ctx context.Context, src Source, rec Record) Report {
	var r Report
	pods, err := src.Pods(ctx)
	if err != nil {
		r.add("", Unknown, "the pods could not be read: %v", err)
		return r
	}
	recorded := make(map[string]PodRecord, len(rec.Pods))
	for _, p := range rec.Pods {
		recorded[p.Name] = p
	}
	ipsKnown, idsKnown := len(pods) > 0, len(pods) > 0
	present := map[string]bool{}
	var servers []server
	for _, p := range pods {
		present[p.Name] = true
		was, ok := recorded[p.Name]
		if !ok {
			r.add(p.Name, Unknown, "is not in the record of %s", rec.RecordedAt.Format(time.RFC3339))
			ipsKnown, idsKnown = false, false
			continue
		}
		if p.UID != was.UID || p.RestartCount != was.RestartCount || !p.StartedAt.Equal(was.StartedAt) {
			r.add(p.Name, PasswordRead, "has run a new container since the record of %s (uid %s, restartCount %d, startedAt %s; recorded %s, %d, %s), "+
				"so its log no longer reaches back to the env roll", rec.RecordedAt.Format(time.RFC3339),
				p.UID, p.RestartCount, p.StartedAt.UTC().Format(time.RFC3339), was.UID, was.RestartCount, was.StartedAt.UTC().Format(time.RFC3339))
		}
		if p.IP == "" {
			r.add(p.Name, Unknown, "has no pod IP")
			ipsKnown, idsKnown = false, false
			continue
		}
		id, err := serverID(ctx, src, p.Name)
		if err != nil {
			r.add(p.Name, Unknown, "its /varz could not be read: %v", err)
			idsKnown = false
		}
		servers = append(servers, server{pod: p, id: id})
	}
	for _, p := range rec.Pods {
		if !present[p.Name] {
			r.add(p.Name, Unknown, "is in the record and not in the StatefulSet now")
			ipsKnown, idsKnown = false, false
		}
	}
	if !ipsKnown {
		r.add("", Unknown, "the hub's pods are not all known, so no route and no log is judged")
		return r
	}
	ips := map[string]bool{}
	ids := map[string]server{}
	for _, s := range servers {
		ips[s.pod.IP] = true
		if s.id == "" {
			continue
		}
		if other, taken := ids[s.id]; taken {
			r.add(s.pod.Name, Unknown, "answered the server id %s that %s answered too", s.id, other.pod.Name)
			idsKnown = false
		}
		ids[s.id] = s
	}
	if !idsKnown {
		r.add("", Unknown, "the hub's server ids are not all known, so routes are judged by IP alone")
		ids = nil
	}
	startFindings := map[string]int{}
	for _, s := range servers {
		split := checkRoutes(ctx, &r, src, s, ips, ids, len(servers)-1)
		auth := checkRoutePort(ctx, &r, src, s.pod.Name)
		startFindings[s.pod.Name] = checkLog(ctx, &r, src, s, ips, split, auth)
	}
	for pod := range checkUnchanged(ctx, &r, src, pods) {
		if i, found := startFindings[pod]; found && i >= 0 {
			r.Findings[i].Verdict = Unknown
			r.Findings[i].Detail += "; the pod changed during the check, so this log may be of a container that started during it, which the next " +
				"check judges against the record"
		}
	}
	return r
}

func checkUnchanged(ctx context.Context, r *Report, src Source, before []Pod) map[string]bool {
	changed := map[string]bool{}
	after, err := src.Pods(ctx)
	if err != nil {
		r.add("", Unknown, "the pods could not be read again after the pass, so a restart during it cannot be ruled out: %v", err)
		return changed
	}
	now := make(map[string]Pod, len(after))
	for _, p := range after {
		now[p.Name] = p
	}
	for _, p := range before {
		q, ok := now[p.Name]
		switch {
		case !ok:
			r.add(p.Name, Unknown, "left the StatefulSet during the check; run it again")
			changed[p.Name] = true
		case q.UID != p.UID || q.IP != p.IP || q.RestartCount != p.RestartCount || !q.StartedAt.Equal(p.StartedAt):
			r.add(p.Name, Unknown, "changed during the check (at its start: uid %s, ip %s, restartCount %d, startedAt %s; at its end: uid %s, ip %s, "+
				"restartCount %d, startedAt %s), so what it read of the pod may be of two containers; run it again", p.UID, p.IP, p.RestartCount,
				p.StartedAt.UTC().Format(time.RFC3339), q.UID, q.IP, q.RestartCount, q.StartedAt.UTC().Format(time.RFC3339))
			changed[p.Name] = true
		}
		delete(now, p.Name)
	}
	for _, q := range after {
		if _, joined := now[q.Name]; joined {
			r.add(q.Name, Unknown, "joined the StatefulSet during the check; run it again")
		}
	}
	return changed
}

const (
	closedRouteReads = 6
	closedRouteWait  = 20 * time.Millisecond
)

func closedRoute(route Route) bool { return route.IP == "" }

func pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func stranger(ids map[string]server, s server, id string) bool {
	owner, hub := ids[id]
	return !hub || owner.pod.Name == s.pod.Name
}

func checkRoutes(ctx context.Context, r *Report, src Source, s server, ips map[string]bool, ids map[string]server, peerCount int) bool {
	var routez Routez
	reads := 0
	found := map[string]bool{}
	passwordRead := func(format string, args ...any) {
		if detail := fmt.Sprintf(format, args...); !found[detail] {
			found[detail] = true
			r.add(s.pod.Name, PasswordRead, "%s", detail)
		}
	}
	for wait := closedRouteWait; ; wait *= 2 {
		reads++
		body, err := src.Monitor(ctx, s.pod.Name, "/routez")
		if err != nil {
			r.add(s.pod.Name, Unknown, "its /routez could not be read: %v", err)
			return false
		}
		if routez, err = ParseRoutez(body); err != nil {
			r.add(s.pod.Name, Unknown, "%v", err)
			return false
		}
		if s.id != "" && routez.ServerID != s.id {
			r.add(s.pod.Name, Unknown, "its /routez answered for the server %s, and its /varz for %s", routez.ServerID, s.id)
			return false
		}
		again := false
		for _, route := range routez.Routes {
			if closedRoute(route) {
				if ids == nil || !stranger(ids, s, route.RemoteID) {
					again = true
					continue
				}
				passwordRead("has a route, which nats-server was closing as /routez was read, to a server that is none of the hub's "+
					"others: remote_id %q, remote_name %q; nats-server lists a route only once its login has passed, so the route credential "+
					"reached that server", route.RemoteID, route.RemoteName)
				continue
			}
			if !ips[route.IP] {
				passwordRead("has a route from an address that is no pod of the hub: ip %s, remote_id %q, remote_name %q",
					route.IP, route.RemoteID, route.RemoteName)
				continue
			}
			if ids == nil {
				continue
			}
			if owner, hub := ids[route.RemoteID]; !hub || owner.pod.Name == s.pod.Name {
				passwordRead("has a route to a server that is none of the hub's others: ip %s, remote_id %q, remote_name %q",
					route.IP, route.RemoteID, route.RemoteName)
			} else if route.IP != owner.pod.IP {
				passwordRead("has a route from another pod's address than the server it names: ip %s, remote_id %q of %s, whose pod IP is "+
					"%s, remote_name %q", route.IP, route.RemoteID, owner.pod.Name, owner.pod.IP, route.RemoteName)
			}
		}
		if !again || reads == closedRouteReads || !pause(ctx, wait) {
			break
		}
	}
	peers := map[string]bool{}
	for _, route := range routez.Routes {
		if closedRoute(route) {
			if ids == nil || !stranger(ids, s, route.RemoteID) {
				r.add(s.pod.Name, Unknown, "its last /routez read, read %d of at most %d, listed a route with no address (remote_id %q, "+
					"remote_name %q): nats-server lists a route it is closing with no address, so the check cannot tell where this one came "+
					"from; check again", reads, closedRouteReads, route.RemoteID, route.RemoteName)
			}
			continue
		}
		if owner, hub := ids[route.RemoteID]; ids != nil && ips[route.IP] && hub && owner.pod.Name != s.pod.Name && route.IP == owner.pod.IP {
			peers[route.RemoteID] = true
		}
	}
	if ids != nil && len(peers) < peerCount {
		r.add(s.pod.Name, Unknown, "has routes to %d of its %d peers, so the hub's mesh is not whole", len(peers), peerCount)
		return true
	}
	return false
}

const routeUser = "route"

const probeGateway = "envoy-infra-routes-probe"

var routeLogins = []struct {
	what    string
	connect []byte
}{
	{"no user", []byte(`CONNECT {"verbose":false,"pedantic":false,"tls_required":false,"gateway":"` + probeGateway + `"}` + "\r\nPING\r\n")},
	{"the user " + routeUser + " and no password", []byte(`CONNECT {"verbose":false,"pedantic":false,"tls_required":false,"user":"` + routeUser +
		`","pass":"","gateway":"` + probeGateway + `"}` + "\r\nPING\r\n")},
}

const refusedLogin = "-ERR 'Authorization Violation'"

func checkRoutePort(ctx context.Context, r *Report, src Source, pod string) authState {
	required, err := routePortAuthRequired(ctx, src, pod)
	if err != nil {
		r.add(pod, Unknown, "%v", err)
		return authUnread
	}
	if !required {
		return authOff
	}
	for _, login := range routeLogins {
		_, answer, err := src.RouteExchange(ctx, pod, login.connect)
		if err != nil {
			r.add(pod, Unknown, "its route port's answer to a route login with %s could not be read, so authorization may fence nothing: %v", login.what, err)
			continue
		}
		if got := strings.TrimSpace(string(answer)); got != refusedLogin {
			r.add(pod, Unknown, "authorization is not in force: its route port took a route login with %s (it answered %q, not %q), so any process "+
				"can join as a route; roll out a password that keeps the minter's rule from env (docs/nats-hub.md, Route authorization)",
				login.what, got, refusedLogin)
		}
	}
	return authOn
}

func routePortAuthRequired(ctx context.Context, src Source, pod string) (bool, error) {
	line, _, err := src.RouteExchange(ctx, pod, nil)
	if err != nil {
		return false, fmt.Errorf("its route port's INFO could not be read: %w", err)
	}
	text, ok := strings.CutPrefix(strings.TrimSpace(string(line)), "INFO ")
	var info struct {
		AuthRequired bool `json:"auth_required"`
	}
	if !ok || json.Unmarshal([]byte(text), &info) != nil {
		return false, errors.New("its route port's first line is no INFO")
	}
	return info.AuthRequired, nil
}
