package main

import (
	"strings"
	"testing"
)

// A request to a public name or a fixed private address the code writes goes to a server outside
// the loaded Go code, whether the URL names it or a base URL takes it by default, not to the
// catch-all routes of the code's own servers. A host the URL names is its service's thing; a
// default that an exported field (or a parameter) can replace stays open and names it. A
// placeholder name a test dialer resolves still reaches the route that names its path.
func TestHTTPOutsideServerIsNotAPrefixRoute(t *testing.T) {
	rows := httpRowsAt(fixture(t, "", `
import ("cmp"; "net/http")
type Reader struct {
	BaseURL string
	HTTP    *http.Client
}
func (r Reader) Members(name string) (*http.Response, error) {
	return r.HTTP.Get(cmp.Or(r.BaseURL, "https://admin.googleapis.com") + "/admin/directory/v1/groups/" + name + "/members")
}
func Token() { http.Post("https://sts.googleapis.com/v1/token", "", nil) }
func Private() { http.Get("https://10.11.12.13/") }
func Placeholder() { http.Get("https://dispatch.example/api/items") }
func Certificates(base, name string) {
	root := "https://privateca.googleapis.com"
	if base != "" {
		root = base
	}
	http.Post(root+"/v1/"+name+"/certificates", "", nil)
}
func items(w http.ResponseWriter, r *http.Request) {}
func install(m *http.ServeMux) {
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {})
	m.HandleFunc("/api/items", items)
}
`))
	for expr, want := range map[string]string{
		`r.HTTP.Get(cmp.Or(r.BaseURL, "https://admin.googleapis.com") + "/admin/directory/v1/groups/" + name + "/members")`: "the URL names admin.googleapis.com by default, a server outside the loaded Go code, but the code can replace the default: field BaseURL of Reader, an exported field",
	} {
		open, ok := rows[expr].To.(openEnd)
		if !ok || !strings.HasPrefix(open.Reason, want) {
			t.Errorf("the row at %s names its outside server and what replaces the default: %+v", expr, rows[expr])
		}
	}
	for expr, want := range map[string]string{
		`http.Post("https://sts.googleapis.com/v1/token", "", nil)`: "outside|Google Security Token Service",
		`http.Get("https://10.11.12.13/")`:                          "outside|10.11.12.13",
	} {
		if to, ok := rows[expr].To.(httpThingEnd); !ok || to.Thing != want {
			t.Errorf("the row at %s reaches %s: %+v", expr, want, rows[expr])
		}
	}
	if to, ok := rows[`http.Get("https://dispatch.example/api/items")`].To.([]end); !ok || len(to) != 1 || to[0].Symbol != "example.org/fixture.items" {
		t.Errorf("a placeholder name reaches the route that names its path: %+v", rows[`http.Get("https://dispatch.example/api/items")`])
	}
	branch := rows[`http.Post(root+"/v1/"+name+"/certificates", "", nil)`]
	if open, ok := branch.To.(openEnd); !ok || !strings.HasPrefix(open.Reason, "the URL names privateca.googleapis.com by default") ||
		!strings.HasSuffix(branch.Via[0].How, "the base URL is one of several base URLs (by default https://privateca.googleapis.com)") {
		t.Errorf("a base URL a branch chooses names its default once: %+v", branch)
	}
}

// A base URL's default (cmp.Or, or a branch that fills an empty value) is the outside service's
// thing when no code outside tests writes the unexported field that would replace it; the loaded
// code holds no _test.go file. A field the code writes keeps the row open and names that write.
func TestHTTPOutsideDefaultIsTheServiceWhenOnlyTestsReplaceIt(t *testing.T) {
	rows := httpRowsAt(fixture(t, "", `
import ("cmp"; "net/http"; "os")
type Client struct{ stsURL, iamURL string }
func NewClient() Client { return Client{iamURL: os.Getenv("IAM_URL")} }
func (c Client) Exchange() { http.Post(cmp.Or(c.stsURL, "https://sts.googleapis.com")+"/v1/token", "", nil) }
func (c Client) Mint(account string) {
	http.Post(cmp.Or(c.iamURL, "https://iamcredentials.googleapis.com")+"/v1/projects/-/serviceAccounts/"+account+":generateAccessToken", "", nil)
}
type Pool struct{ caURL string }
func (p Pool) Create(name string) {
	endpoint := p.caURL
	if endpoint == "" {
		endpoint = "https://privateca.googleapis.com"
	}
	http.Post(endpoint+"/v1/"+name+"/certificates", "", nil)
}
`))
	for expr, want := range map[string]string{
		`http.Post(cmp.Or(c.stsURL, "https://sts.googleapis.com")+"/v1/token", "", nil)`: "outside|Google Security Token Service",
		`http.Post(endpoint+"/v1/"+name+"/certificates", "", nil)`:                       "outside|privateca.googleapis.com",
	} {
		r := rows[expr]
		if to, ok := r.To.(httpThingEnd); !ok || to.Thing != want || len(r.Via) != 1 || !strings.Contains(r.Via[0].How, "which no code outside _test.go files writes") {
			t.Errorf("the default of the row at %s always applies, so it reaches %s: %+v", expr, want, r)
		}
	}
	mint := rows[`http.Post(cmp.Or(c.iamURL, "https://iamcredentials.googleapis.com")+"/v1/projects/-/serviceAccounts/"+account+":generateAccessToken", "", nil)`]
	if open, ok := mint.To.(openEnd); !ok || !strings.Contains(open.Reason, "the code can replace the default: field iamURL of Client, which the code sets at fixture.go:5") {
		t.Errorf("a default that code outside tests replaces stays open and names the write: %+v", mint)
	}
}

// A WebSocket dialer whose own dial function opens a Unix socket reaches the program that listens
// on that socket, as the Codex bridge reaches the app-server it starts; a catch-all route of a TCP
// server does not explain the request.
func TestHTTPUnixSocketDialIsNotAPrefixRoute(t *testing.T) {
	rows := httpRowsAt(fixture(t, `require github.com/gorilla/websocket v1.5.3`, `
import ("context"; "net"; "net/http"; "github.com/gorilla/websocket")
func Connect(ctx context.Context, path string) error {
	var network net.Dialer
	dialer := websocket.Dialer{
		NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return network.DialContext(ctx, "unix", path)
		},
	}
	conn, _, err := dialer.DialContext(ctx, "ws://localhost/", nil)
	if err == nil {
		conn.Close()
	}
	return err
}
func install(m *http.ServeMux) { m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {}) }
`))
	call := rows[`dialer.DialContext(ctx, "ws://localhost/", nil)`]
	open, ok := call.To.(openEnd)
	if !ok || !strings.HasPrefix(open.Reason, "the request goes over the Unix socket the client's own dial function opens at fixture.go:") {
		t.Fatalf("the open reason names the Unix socket: %+v", call)
	}
}
