package closer

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

const (
	systemAccount = "$SYS"
	globalAccount = "$G"
	cutInbox      = natsgrant.ConnectionCutInbox
)

type login struct {
	name       string
	labels     []string
	account    string
	pub, sub   []string
	asked      chan struct{}
	held       <-chan struct{}
	clientName string
}

type hub struct {
	names []string
	urls  map[string]string

	mu     sync.Mutex
	logins map[string]login
}

func startHub(t *testing.T, static ...testnats.StaticUser) *hub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	cluster := testnats.StartClusterWithCallout(t, 3, keys, static...)
	urls := map[string]string{}
	for i, server := range cluster.Servers {
		urls[cluster.Name(i)] = server.URL()
	}
	h := newHub(t, keys, urls)
	h.awaitMesh(t)
	return h
}

func newHub(t *testing.T, keys testnats.CalloutKeys, urls map[string]string) *hub {
	t.Helper()
	h := &hub{urls: urls, logins: map[string]login{}}
	for name := range urls {
		h.names = append(h.names, name)
	}
	slices.Sort(h.names)
	for _, name := range h.names {
		h.answerLogins(t, keys, urls[name])
	}
	return h
}

func signIn(t testing.TB, url string, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(url, append(options, nats.NoReconnect(), nats.Timeout(testwait.Margin()))...)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func (h *hub) answerLogins(t *testing.T, keys testnats.CalloutKeys, url string) {
	t.Helper()
	issuer, err := nkeys.FromSeed([]byte(keys.IssuerSeed))
	require.NoError(t, err)
	curve, err := nkeys.FromSeed([]byte(keys.XKeySeed))
	require.NoError(t, err)
	service := signIn(t, url, testnats.SeedOption(t, keys.ServiceSeed))
	_, err = service.QueueSubscribe("$SYS.REQ.USER.AUTH", "sign-in", func(msg *nats.Msg) {
		go func() {
			serverKey := msg.Header.Get("Nats-Server-Xkey")
			opened, err := curve.Open(msg.Data, serverKey)
			if err != nil {
				t.Errorf("open a sign-in's request: %v", err)
				return
			}
			answer, err := h.judge(issuer, string(opened))
			if err != nil {
				t.Errorf("answer a sign-in: %v", err)
				return
			}
			sealed, err := curve.Seal([]byte(answer), serverKey)
			if err != nil {
				t.Errorf("seal a sign-in's answer: %v", err)
				return
			}
			_ = msg.Respond(sealed)
		}()
	})
	require.NoError(t, err)
	require.NoError(t, service.Flush())
}

func (h *hub) judge(issuer nkeys.KeyPair, request string) (string, error) {
	claims, err := jwt.DecodeAuthorizationRequestClaims(request)
	if err != nil {
		return "", err
	}
	h.mu.Lock()
	in, known := h.logins[cmp.Or(claims.ConnectOptions.Token, claims.ConnectOptions.Password)]
	h.mu.Unlock()
	response := jwt.NewAuthorizationResponseClaims(claims.UserNkey)
	response.Audience = claims.Server.ID
	if !known {
		response.Error = "no such token"
		return response.Encode(issuer)
	}
	if in.held != nil {
		close(in.asked)
		<-in.held
	}
	user := jwt.NewUserClaims(claims.UserNkey)
	user.Audience = in.account
	user.Name = in.name
	user.Tags.Add(natslevel.Tag(natslevel.Newest()))
	user.Tags.Add(in.labels...)
	user.Pub.Allow.Add(in.pub...)
	user.Sub.Allow.Add(in.sub...)
	if response.Jwt, err = user.Encode(issuer); err != nil {
		return "", err
	}
	return response.Encode(issuer)
}

func (h *hub) token(in login) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if in.account == "" {
		in.account, in.pub, in.sub = globalAccount, []string{"mail.>"}, []string{"mail.>", "_INBOX.>"}
	}
	token := fmt.Sprintf("token-%d", len(h.logins))
	h.logins[token] = in
	return token
}

func (h *hub) cutLogin() []nats.Option {
	return []nats.Option{
		nats.Token(h.token(login{
			name: "connection-cut/example", labels: []string{"envoy-service:closer"}, account: systemAccount,
			pub: natsgrant.ConnectionCut().Publish, sub: natsgrant.ConnectionCut().Subscribe,
		})),
		nats.CustomInboxPrefix(cutInbox),
	}
}

func (h *hub) connect(t testing.TB, server string, in login) *client {
	t.Helper()
	conn := signIn(t, h.urls[server], nats.Token(h.token(in)), nats.Name(in.clientName))
	return newClient(t, server, conn)
}

type client struct {
	*nats.Conn
	server string
	id     uint64
}

func newClient(t testing.TB, server string, conn *nats.Conn) *client {
	t.Helper()
	id, err := conn.GetClientID()
	require.NoError(t, err)
	return &client{Conn: conn, server: server, id: id}
}

func (c *client) awaitCut(t testing.TB) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("connection %d of %s to be cut", c.id, c.server), c.IsClosed)
}

func (h *hub) awaitMesh(t *testing.T) {
	t.Helper()
	for _, name := range h.names {
		conn := signIn(t, h.urls[name], h.cutLogin()...)
		var mu sync.Mutex
		var seen []string
		_, err := conn.Subscribe(cutInbox+".mesh", func(msg *nats.Msg) {
			var answer wireAnswer
			if json.Unmarshal(msg.Data, &answer) != nil {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Contains(seen, answer.Server.Name) {
				seen = append(seen, answer.Server.Name)
			}
		})
		require.NoError(t, err)
		testwait.Until(t, name+" to reach every server of the hub", func() ([]string, bool) {
			require.NoError(t, conn.PublishRequest("$SYS.REQ.SERVER.PING.CONNZ", cutInbox+".mesh", []byte(`{"limit":1}`)))
			require.NoError(t, conn.Flush())
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(seen), len(seen) == len(h.names)
		})
		conn.Close()
	}
}

type wireAnswer struct {
	Server struct {
		Name string `json:"name"`
	} `json:"server"`
	Data map[string]any `json:"data"`
}

type door struct {
	url      string
	listener net.Listener
	hub      *hub
	lands    func(dial int) string

	mu             sync.Mutex
	clock          clock.Clock
	dials          int
	open           map[string]int
	conns          map[net.Conn]struct{}
	lists          int
	surveys        int
	holding        string
	holdsQuestions bool
	withheld       []withheld
	edit           func(server string, data map[string]any)
}

type withheld struct {
	list    bool
	at      time.Time
	deliver func()
}

func startDoor(t *testing.T, h *hub, lands func(dial int) string) *door {
	t.Helper()
	listener, err := testport.ListenLoopback()
	require.NoError(t, err)
	d := &door{url: "nats://" + listener.Addr().String(), listener: listener, hub: h, lands: lands, clock: clock.Real(), open: map[string]int{}, conns: map[net.Conn]struct{}{}}
	t.Cleanup(func() {
		_ = listener.Close()
		d.mu.Lock()
		defer d.mu.Unlock()
		for conn := range d.conns {
			_ = conn.Close()
		}
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go d.pass(client)
		}
	}()
	return d
}

func eachTwice(h *hub) func(int) string {
	return func(dial int) string { return h.names[dial/2%len(h.names)] }
}

func (d *door) pass(client net.Conn) {
	d.mu.Lock()
	name := d.lands(d.dials)
	d.dials++
	d.mu.Unlock()
	address, err := url.Parse(d.hub.urls[name])
	if err != nil {
		_ = client.Close()
		return
	}
	server, err := net.Dial("tcp", address.Host)
	if err != nil {
		_ = client.Close()
		return
	}
	d.mu.Lock()
	d.open[name]++
	d.conns[client], d.conns[server] = struct{}{}, struct{}{}
	d.mu.Unlock()
	ended := sync.OnceFunc(func() {
		_ = client.Close()
		_ = server.Close()
		d.mu.Lock()
		defer d.mu.Unlock()
		d.open[name]--
		delete(d.conns, client)
		delete(d.conns, server)
	})
	go func() {
		defer ended()
		d.down(server, client)
	}()
	defer ended()
	write, lines := messagesTo(server), bufio.NewReader(client)
	for {
		line, payload, fields, err := testnats.ReadMessage(lines, "PUB", "HPUB")
		if err != nil {
			return
		}
		if len(fields) == 4 && fields[1] == "$SYS.REQ.SERVER.PING.CONNZ" {
			if asked := d.count(payload); d.withhold(asked, true, true, func() { _ = write(line, payload) }) {
				continue
			}
		}
		if write(line, payload) != nil {
			return
		}
	}
}

func messagesTo(conn net.Conn) func(line, payload []byte) error {
	var writing sync.Mutex
	return func(line, payload []byte) error {
		writing.Lock()
		defer writing.Unlock()
		_, err := conn.Write(append(line, payload...))
		return err
	}
}

func (d *door) count(question []byte) (server string) {
	var asked struct {
		Server string `json:"server_name"`
	}
	_ = json.Unmarshal(question, &asked)
	d.mu.Lock()
	defer d.mu.Unlock()
	if asked.Server == "" {
		d.surveys++
	} else {
		d.lists++
	}
	return asked.Server
}

func (d *door) down(server, client net.Conn) {
	write, lines := messagesTo(client), bufio.NewReader(server)
	for {
		line, payload, fields, err := testnats.ReadMessage(lines, "MSG", "HMSG")
		if err != nil {
			return
		}
		if fields[0] == "MSG" {
			var answer wireAnswer
			if json.Unmarshal(payload, &answer) == nil && answer.Data["connections"] != nil {
				line, payload = d.edited(answer, payload, line, fields)
				if d.withhold(answer.Server.Name, false, answer.Data["limit"] != 1.0, func() { _ = write(line, payload) }) {
					continue
				}
			}
		}
		if write(line, payload) != nil {
			return
		}
	}
}

func (d *door) edited(answer wireAnswer, payload, line []byte, fields []string) ([]byte, []byte) {
	d.mu.Lock()
	edit := d.edit
	d.mu.Unlock()
	if edit == nil {
		return line, payload
	}
	var whole map[string]any
	if json.Unmarshal(payload, &whole) != nil {
		return line, payload
	}
	edit(answer.Server.Name, whole["data"].(map[string]any))
	changed, err := json.Marshal(whole)
	if err != nil {
		return line, payload
	}
	fields[len(fields)-1] = fmt.Sprint(len(changed))
	return []byte(strings.Join(fields, " ") + "\r\n"), append(changed, "\r\n"...)
}

func (d *door) withhold(server string, question, list bool, deliver func()) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.holding != server || d.holdsQuestions != question {
		return false
	}
	d.withheld = append(d.withheld, withheld{list: list, at: d.clock.Now(), deliver: deliver})
	return true
}

func (d *door) hold(server string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.holding = server
}

func (d *door) holdQuestions(server string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.holding, d.holdsQuestions = server, true
}

func (d *door) heldLists() int { return d.heldListsFrom(time.Time{}) }

func (d *door) heldListsFrom(first time.Time) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	lists := 0
	for _, each := range d.withheld {
		if each.list && !each.at.Before(first) {
			lists++
		}
	}
	return lists
}

func (d *door) releaseFirstList() {
	d.mu.Lock()
	first := slices.IndexFunc(d.withheld, func(each withheld) bool { return each.list })
	deliver := d.withheld[first].deliver
	d.withheld = slices.Delete(d.withheld, first, first+1)
	d.mu.Unlock()
	deliver()
}

func (d *door) releaseUntil(last time.Time) {
	var due []withheld
	d.mu.Lock()
	d.withheld = slices.DeleteFunc(d.withheld, func(each withheld) bool {
		if each.at.After(last) {
			return false
		}
		due = append(due, each)
		return true
	})
	d.mu.Unlock()
	for _, each := range due {
		each.deliver()
	}
}

func (d *door) releaseAll() {
	d.mu.Lock()
	all := d.withheld
	d.withheld, d.holding, d.holdsQuestions = nil, "", false
	d.mu.Unlock()
	for _, each := range all {
		each.deliver()
	}
}

func (d *door) change(edit func(server string, data map[string]any)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.edit = edit
}

func (d *door) land(lands func(dial int) string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lands = lands
}

func (d *door) questions() (lists, surveys int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lists, d.surveys
}

func (d *door) dialled() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.dials
}

func (d *door) standing() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	standing := map[string]int{}
	for name, n := range d.open {
		if n > 0 {
			standing[name] = n
		}
	}
	return standing
}
