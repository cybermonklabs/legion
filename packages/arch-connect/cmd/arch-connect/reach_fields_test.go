package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// An if on a field of a parameter (the receiver, a parameter spilled for its address or for a
// closure, a captured one) that no value the program gives the field can take marks what only its
// closed side reaches. A program that sets the field to a constant that takes the side settles it;
// so does a run-time value, a call that takes the field's address, an interface that reflection
// can set the field through (exported fields only, also through other values), and a conversion
// from another struct type or to unsafe.Pointer. Generic code that reflects on its type parameter,
// passes it on, or is outside the repository opens its type argument's exported fields. Constants
// that all decide the if the same way still close it. A function reached with no such if, or with one the field alone does not decide,
// stays settled.
func TestReachPlacementFieldBranches(t *testing.T) {
	const bus = `package bus

import (
	"encoding/json"
	"flag"
	"net/url"
	"os"
	"sync/atomic"
	"unsafe"
)

type connectOpts struct {
	background bool
	retries    int
	mode       string
	Verbose    bool
	hidden     bool
	level      int
	shared     bool
	ratio      float64
}

// publicOpts has connectOpts's fields; a conversion copies them all.
type publicOpts connectOpts

type Option func(*connectOpts)

func Background() Option { return func(o *connectOpts) { o.background = true } }

func Retries() Option { return func(o *connectOpts) { o.retries = len(os.Args) } }

func Flags() Option { return func(o *connectOpts) { flag.StringVar(&o.mode, "mode", "", "mode") } }

// holder leads reflection to connectOpts through an exported field.
type holder struct {
	Opts []*connectOpts
	Next *holder
}

func Load() Option {
	return func(o *connectOpts) { _ = json.Unmarshal([]byte(os.Args[1]), &holder{Opts: []*connectOpts{o}}) }
}

// Raw sets background through unsafe.Pointer.
func Raw() Option { return func(o *connectOpts) { *(*bool)(unsafe.Pointer(o)) = true } }

func Quieter() Option {
	return func(o *connectOpts) { o.level = 1 }
}

func Louder() Option {
	return func(o *connectOpts) { o.level = 2 }
}

// Calm stores 1 as well; its name comes first.
func Calm() Option { return func(o *connectOpts) { o.level = 1 } }

func Public() Option {
	return func(o *connectOpts) {
		p := publicOpts{shared: true}
		*o = connectOpts(p)
	}
}

type Client struct {
	closed bool
	hook   func()
}

func (c *Client) Close() error {
	c.closed = true
	c.hook = nil
	return nil
}

func Connect(options ...Option) *Client {
	var opts connectOpts
	for _, o := range options {
		o(&opts)
	}
	return newClient(opts)
}

// newClient's opts is spilled, for the closure and for its address.
func newClient(opts connectOpts) *Client {
	c := &Client{}
	retry := func() {
		if opts.retries > 0 {
			retryLoop()
		}
	}
	retry()
	if opts.background {
		startBackground()
	}
	if opts.shared {
		share()
	}
	pick(opts)
	watchOpts(&opts)
	opts.noise()
	opts.over(7)
	c.finish()
	_ = c.events()
	localRead()
	if u, err := url.Parse(os.Args[0]); err == nil {
		stdRead(u)
	}
	always()
	return c
}

// A channel's direction changes; no struct is converted.
func (c *Client) events() <-chan *Client {
	ch := make(chan *Client, 1)
	ch <- c
	return ch
}

// localRead reads fields of variables that are no parameters.
func localRead() {
	v := connectOpts{}
	if v.background {
		localField()
	}
	p := &connectOpts{}
	if p.hidden {
		localPointer()
	}
}

// Code outside the repository sets url.URL's fields.
func stdRead(u *url.URL) {
	if u.ForceQuery {
		stdOnly()
	}
}

// pick's parameter is spilled for its address; the field is on the comparison's right.
func pick(opts connectOpts) {
	if "debug" == opts.mode {
		debugDump()
	}
}

// watchOpts's pointer is spilled for the closure.
func watchOpts(o *connectOpts) {
	check := func() {
		quiet := !o.Verbose
		if !quiet {
			verboseLog()
		}
	}
	check()
	if o.hidden {
		hiddenLog()
	}
}

func (o *connectOpts) noise() {
	if o.level > 5 {
		loud()
	}
	if o.level > 1 {
		louder()
	}
	if o.level > len(os.Args) {
		wide()
	}
	if o.level < 2 {
		softer()
	}
	if o.ratio > 0.5 {
		ratioHigh()
	}
}

// over compares the field with a constant its caller passes.
func (o *connectOpts) over(n int) {
	if o.level > n {
		overLoud()
	}
}

func (c *Client) finish() {
	if c.closed {
		drain()
	}
	if c.hook != nil {
		c.hook()
	}
}

// Request comes from JSON that generic code decodes, or from code that sets nothing.
type Request struct {
	Kind   string
	secret bool
}

func decodeInto[T any](data []byte) T {
	var v T
	_ = json.Unmarshal(data, &v)
	return v
}

// decodeVia passes its type parameter on.
func decodeVia[T any](data []byte) T { return decodeInto[T](data) }

type envelope[T any] struct{ Body T }

// decodeLater reflects in a closure, through a generic type.
func decodeLater[T any]() func([]byte) T {
	return func(data []byte) T {
		var e envelope[T]
		_ = json.Unmarshal(data, &e)
		return e.Body
	}
}

// decodeWrapped reflects through a struct with no name.
func decodeWrapped[T any](data []byte) T {
	var w struct{ Item T }
	_ = json.Unmarshal(data, &w)
	return w.Item
}

// first puts no value of its type parameter into an interface.
func first[T any](xs []T) T { return xs[0] }

func ServeDecoded() bool { return serve(decodeInto[Request]([]byte(os.Args[1]))) }

func ServeVia() bool { return serve(decodeVia[Request]([]byte(os.Args[1]))) }

func ServeLater() bool { return serve(decodeLater[Request]()([]byte(os.Args[1]))) }

func ServeWrapped() bool { return serve(decodeWrapped[Request]([]byte(os.Args[1]))) }

func ServeFirst() bool { return serve(first([]Request{{}})) }

func ServeEmpty() bool { return serve(Request{}) }

// ServeAtomic gives Request to generic code outside the repository.
func ServeAtomic() bool {
	var p atomic.Pointer[Request]
	p.Store(&Request{})
	return serve(*p.Load())
}

func serve(r Request) bool {
	if r.Kind == "agent" {
		agentCall()
	}
	if r.secret {
		secretCall()
	}
	return true
}

func agentCall() {}

// AgentRequest runs only as a package initializer's call.
func AgentRequest() Request { return Request{Kind: "agent"} }

func secretCall() {}

func retryLoop() {}

func startBackground() {}

func share() {}

func debugDump() {}

func verboseLog() {}

func hiddenLog() {}

func loud() {}

func louder() {}

func drain() {}

func wide() {}

func softer() {}

func ratioHigh() {}

func overLoud() {}

func localField() {}

func localPointer() {}

func stdOnly() {}

func always() {}
`
	main := func(call string) string {
		return "package main\n\nimport \"github.com/sjawhar/envoy/bus\"\n\nfunc main() {\n\t_ = " + call + "\n}\n"
	}
	names := []string{"background", "closer", "flags", "level", "load", "plain", "public", "raw", "retry"}
	calls := map[string]string{
		"background": "bus.Connect(bus.Background())",
		"closer":     "bus.Connect().Close()",
		"flags":      "bus.Connect(bus.Flags())",
		"level":      "bus.Connect(bus.Quieter(), bus.Louder(), bus.Calm())",
		"load":       "bus.Connect(bus.Load())",
		"plain":      "bus.Connect()",
		"public":     "bus.Connect(bus.Public())",
		"raw":        "bus.Connect(bus.Raw())",
		"retry":      "bus.Connect(bus.Retries())",
	}
	serves := []string{"atomic", "decode", "empty", "first", "later", "via", "wrapped"}
	for name, fn := range map[string]string{"atomic": "ServeAtomic", "decode": "ServeDecoded", "empty": "ServeEmpty", "first": "ServeFirst", "later": "ServeLater", "via": "ServeVia", "wrapped": "ServeWrapped"} {
		calls[name] = "bus." + fn + "()"
	}
	files := map[string]string{
		".github/workflows/release.yaml": strings.ReplaceAll(reachReleaseShipsDispatch, "./cmd/dispatch", "./cmd/"+strings.Join(append(slices.Clone(names), serves...), " ./cmd/")) +
			"      - run: go build ./cmd/preset\n        working-directory: packages/envoy/infra\n",
		"packages/envoy/go.mod":                   reachEnvoyMod,
		"packages/envoy/bus/bus.go":               bus,
		"packages/envoy/bus/presets/presets.go":   "package presets\n\nimport \"github.com/sjawhar/envoy/bus\"\n\nvar Agent = bus.AgentRequest()\n",
		"packages/envoy/infra/go.mod":             "module github.com/sjawhar/envoy/infra\n\ngo 1.27.3\n\nrequire github.com/sjawhar/envoy v0.0.0\n\nreplace github.com/sjawhar/envoy => ../\n",
		"packages/envoy/infra/cmd/preset/main.go": "package main\n\nimport (\n\t\"github.com/sjawhar/envoy/bus\"\n\t_ \"github.com/sjawhar/envoy/bus/presets\"\n)\n\nfunc main() { _ = bus.ServeEmpty() }\n",
	}
	programs := map[string]string{}
	for _, name := range append(slices.Clone(names), serves...) {
		files["packages/envoy/cmd/"+name+"/main.go"] = main(calls[name])
		programs[name] = "prog:packages/envoy/cmd/" + name
	}
	p := reachPlace(t, files)
	const pkg = "github.com/sjawhar/envoy/bus."
	except := func(skip ...string) []string {
		var out []string
		for _, name := range names {
			if !strings.Contains(" "+strings.Join(skip, " ")+" ", " "+name+" ") {
				out = append(out, programs[name])
			}
		}
		return out
	}
	all := except()
	wantPruned := func(fn string, pruned ...string) {
		t.Helper()
		reachWantPlaced(t, p, pkg+fn, reachMinus(all, pruned...)...)
		reachWantPruned(t, p, pkg+fn, pruned...)
	}
	wantPruned("startBackground", except("background", "public", "raw")...)
	wantPruned("retryLoop", except("retry", "public", "raw")...)
	wantPruned("debugDump", except("flags", "public", "raw")...)
	wantPruned("verboseLog", except("load", "public", "raw")...)
	wantPruned("hiddenLog", except("public", "raw")...)
	wantPruned("loud", except("public", "raw")...)
	wantPruned("overLoud", except("public", "raw")...)
	wantPruned("louder", except("level", "public", "raw")...)
	wantPruned("softer")
	wantPruned("share", except("public", "raw")...)
	wantPruned("drain", except("closer")...)
	wantPruned("localField")
	wantPruned("localPointer")
	wantPruned("stdOnly")
	const preset = "prog:packages/envoy/infra/cmd/preset"
	reachWantPlaced(t, p, pkg+"agentCall", programs["atomic"], programs["decode"], programs["later"], programs["via"], programs["wrapped"], preset)
	reachWantPruned(t, p, pkg+"agentCall", programs["empty"], programs["first"])
	reachWantPlaced(t, p, pkg+"secretCall")
	reachWantPruned(t, p, pkg+"secretCall", programs["atomic"], programs["decode"], programs["empty"], programs["first"], programs["later"], programs["via"], programs["wrapped"], preset)
	wantPruned("wide")
	wantPruned("ratioHigh")
	wantPruned("always")

	line := func(text string) int {
		for i, l := range strings.Split(bus, "\n") {
			if strings.HasPrefix(l, text) {
				return i + 1
			}
		}
		t.Fatalf("fixture lacks %q", text)
		return 0
	}
	side := "runs in this program only through a side of the if at packages/envoy/bus/bus.go:%d (in %s) that no path here takes: its condition reads %s"
	mark := p.Pruned[pkg+"startBackground"][programs["plain"]]
	if want := fmt.Sprintf(side+", a field no code in this program sets, so it is always false", line("\tif opts.background {"), "bus.newClient", "opts.background"); mark.SettledWhy != want {
		t.Errorf("settled_why = %q, want %q", mark.SettledWhy, want)
	}
	if mark.Branch != (reachFileLine{"packages/envoy/bus/bus.go", line("\tif opts.background {")}) || mark.SetAt != nil {
		t.Errorf("branch = %+v, set_at = %+v; want bus.go:%d and none", mark.Branch, mark.SetAt, line("\tif opts.background {"))
	}
	mark = p.Pruned[pkg+"loud"][programs["level"]]
	calm := line("func Calm()")
	if want := fmt.Sprintf(side+", which is 0 unless set, and this program sets it only to 1, 2 (bus.Calm$1, packages/envoy/bus/bus.go:%d)", line("\tif o.level > 5 {"), "(*bus.connectOpts).noise", "o.level", calm); mark.SettledWhy != want {
		t.Errorf("settled_why = %q, want %q", mark.SettledWhy, want)
	}
	if mark.SetAt == nil || *mark.SetAt != (reachFileLine{"packages/envoy/bus/bus.go", calm}) {
		t.Errorf("set_at = %+v, want bus.go:%d", mark.SetAt, calm)
	}
	for _, c := range []struct{ fn, in, read, at string }{
		{"retryLoop", "bus.newClient$1", "opts.retries", "\t\tif opts.retries > 0 {"},
		{"debugDump", "bus.pick", "opts.mode", "\tif \"debug\" == opts.mode {"},
		{"verboseLog", "bus.watchOpts$1", "o.Verbose", "\t\tif !quiet {"},
		{"hiddenLog", "bus.watchOpts", "o.hidden", "\tif o.hidden {"},
		{"drain", "(*bus.Client).finish", "c.closed", "\tif c.closed {"},
	} {
		got := p.Pruned[pkg+c.fn][programs["plain"]].SettledWhy
		if want := fmt.Sprintf(side+",", line(c.at), c.in, c.read); !strings.HasPrefix(got, want) {
			t.Errorf("%s's settled_why = %q, want it to start %q", c.fn, got, want)
		}
	}
	if got := p.Counts.Pruned; got != 76 {
		t.Errorf("counts.pruned_placements = %d, want 76", got)
	}
}

// A field that a constructor sets from its parameter takes what the program's calls pass, a few
// calls up, and an if can read it through fields of a parameter (r.issue.cacheURL, the shape of
// role-init's issuePodClone). A run-time value, a constant that takes the side, a chain longer
// than the rule follows, a method (an interface call can pass anything), and a constructor taken
// as a value each keep the side open.
func TestReachPlacementFieldParams(t *testing.T) {
	const pod = `package pod

import "os"

type gitHubSource struct{ token string }

type source struct {
	gitHubSource
	cacheURL string
}

type pod struct {
	source
	dir string
}

type remote struct{ issue *pod }

func ForPod(token, cacheURL string) source {
	return source{gitHubSource: gitHubSource{token}, cacheURL: cacheURL}
}

func Wrapped(cacheURL string) source { return ForPod("t", cacheURL) }

func Two(cacheURL string) source { return Wrapped(cacheURL) }

func Three(cacheURL string) source { return Two(cacheURL) }

type setter interface{ set(string) }

func (s *source) set(cacheURL string) { s.cacheURL = cacheURL }

func Via() {
	var s source
	var x setter = &s
	x.set(os.Getenv("CACHE"))
	s.set("")
	Clone(s)
}

func Valued(build func(token, cacheURL string) source) {
	Clone(build("t", os.Getenv("CACHE")))
	_ = ForPod("t", "")
}

func open(s source) remote { return remote{issue: &pod{source: s}} }

func Clone(s source) { clone(open(s)) }

func clone(r remote) {
	issue := r.issue
	switch {
	case issue.cacheURL != "":
		stream()
	default:
		plain()
	}
}

func stream() {}

func plain() {}
`
	calls := map[string]string{
		"empty":   `pod.Clone(pod.ForPod("t", ""))`,
		"wrapped": `pod.Clone(pod.Wrapped(""))`,
		"two":     `pod.Clone(pod.Two(""))`,
		"three":   `pod.Clone(pod.Three(""))`,
		"env":     `pod.Clone(pod.ForPod("t", os.Getenv("CACHE")))`,
		"set":     `pod.Clone(pod.ForPod("t", "http://cache"))`,
		"via":     `pod.Via()`,
		"valued":  `pod.Valued(pod.ForPod)`,
	}
	names := slices.Sorted(maps.Keys(calls))
	files := map[string]string{
		".github/workflows/release.yaml": strings.ReplaceAll(reachReleaseShipsDispatch, "./cmd/dispatch", "./cmd/"+strings.Join(names, " ./cmd/")),
		"packages/envoy/go.mod":          reachEnvoyMod,
		"packages/envoy/pod/pod.go":      pod,
	}
	programs := map[string]string{}
	for _, name := range names {
		files["packages/envoy/cmd/"+name+"/main.go"] = "package main\n\nimport (\n\t\"os\"\n\n\t\"github.com/sjawhar/envoy/pod\"\n)\n\nvar _ = os.Args\n\nfunc main() {\n\t" + calls[name] + "\n}\n"
		programs[name] = "prog:packages/envoy/cmd/" + name
	}
	p := reachPlace(t, files)
	const pkg = "github.com/sjawhar/envoy/pod."
	ids := func(names ...string) []string {
		var out []string
		for _, name := range names {
			out = append(out, programs[name])
		}
		slices.Sort(out)
		return out
	}
	reachWantPlaced(t, p, pkg+"stream", ids("env", "set", "three", "via", "valued")...)
	reachWantPruned(t, p, pkg+"stream", ids("empty", "two", "wrapped")...)
	reachWantPlaced(t, p, pkg+"plain", ids(names...)...)
	reachWantPruned(t, p, pkg+"plain")

	line := func(text string) int {
		for i, l := range strings.Split(pod, "\n") {
			if strings.HasPrefix(l, text) {
				return i + 1
			}
		}
		t.Fatalf("fixture lacks %q", text)
		return 0
	}
	for _, name := range []string{"empty", "two", "wrapped"} {
		mark := p.Pruned[pkg+"stream"][programs[name]]
		main := "packages/envoy/cmd/" + name + "/main.go"
		want := fmt.Sprintf(`runs in this program only through a side of the if at packages/envoy/pod/pod.go:%d (in pod.clone) that no path here takes: its condition reads r.issue.cacheURL, which is "" unless set, and this program sets it only to "" (main.main, %s:12)`, line("\tcase issue.cacheURL"), main)
		if mark.SettledWhy != want {
			t.Errorf("%s: settled_why = %q, want %q", name, mark.SettledWhy, want)
		}
		if mark.SetAt == nil || *mark.SetAt != (reachFileLine{main, 12}) {
			t.Errorf("%s: set_at = %+v, want %s:12", name, mark.SetAt, main)
		}
	}
}
