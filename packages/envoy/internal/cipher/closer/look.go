package closer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslevel"
)

const (
	listSubject = "$SYS.REQ.SERVER.PING.CONNZ"
	kickSubject = "$SYS.REQ.SERVER.%s.KICK"

	sessionUserPrefix = "session/"

	settle     = 5 * time.Second
	answerWait = time.Second
	answerLife = natsgrant.CalloutUserLife
	kickWait   = 5 * time.Second
)

// Connection contains only the authenticated session user and the tags supplied by the callout: the labels,
// and beside them the tag of the login level.
type Connection struct {
	User   string
	Labels []string
}

// Row is one end whose connections have to go. Number and Cause are the caller's own: a Cut brings
// them back, and the closer reads neither. Label is the ended record as natscallout.NewLabel spells it
// on a connection. Age is the time since the row was found. ReadAt is a reading of Options.Clock from after
// Age was read, so that no row counts as older than it is; its zero value stands for the start of Look.
type Row struct {
	Number int64
	Label  string
	ReadAt time.Time
	Cause  string
	Age    time.Duration
	Holds  func(Connection) bool
}

// Cut is one connection that the closer had its server end: the server's name and the number that the
// connection has there, the user that the sign-in named, and the rows that it was found for.
// Unlabelled is whether it was found by that user alone. PendingBytes is what the server had still to
// send it when it was listed. Err is why the server did not end it, nil where it did.
type Cut struct {
	Server       string
	Connection   uint64
	User         string
	Rows         []Row
	Unlabelled   bool
	PendingBytes int
	Err          error
}

// Inquiry asks each of Servers whether it holds a connection of Session, the session's id. It has none
// ended. Look and Question are the caller's own, which each Reply brings back.
type Inquiry struct {
	Look     string
	Question int
	Session  string
	Servers  []string
}

// Reply is one server's answer to an Inquiry. Present is whether it listed a connection that signed in as
// the session, whatever its labels and its age. A CONNECT that is not judged yet names a user too, and is
// no such connection. Only a whole list says that a server holds none.
type Reply struct {
	Look     string
	Question int
	Server   string
	Present  bool
}

// State is what a look found out about one row.
type State string

// A row is Finished once every named server has answered, to a question from at least 5 seconds after
// the row's find, that it holds no connection of the row, and no other server has answered. Else the
// first of these that holds is its state: a named server gave no whole list in time (ServerSilent), a
// server answered that is not named (ServerUnnamed), a connection of the row was still listed
// (ConnectionStays), or the 5 seconds are not over (Waiting).
const (
	Finished        State = "finished"
	ServerSilent    State = "server_silent"
	ServerUnnamed   State = "server_unnamed"
	ConnectionStays State = "connection_stays"
	Waiting         State = "waiting"
)

// Report is what one look found out. States holds one state for each row, in the order of the rows.
// Silent are the named servers that gave no whole list in time, and Unnamed the others that answered.
// Unheld are the named servers to which the closer had no connection of its own as the look began, and
// DialErr is why its last dial of the hub failed, nil where that one connected. Replies are the servers'
// answers to the inquiries of this look, and those to earlier ones that came since the look before.
type Report struct {
	States  []State
	Silent  []string
	Unnamed []string
	Unheld  []string
	DialErr error
	Replies []Reply
}

// Look asks each named server for its whole list of connections, has it end each one that is a row's,
// and reports on the rows. It tells what the lists say to the inquiries too, for which it asks the servers
// alone that they name. Without a row and an inquiry it asks nothing.
//
// A server is asked over the connection to it. One without such a connection, or that gave no whole
// list within a second, is asked over all the others, for one second more. A list that comes later
// still ends the connections of the rows it was asked for, and finishes none. To an inquiry it is an
// answer as any other, which the next look tells. A second question to
// every server at once finds those that are not named, for which each look listens for a second.
//
// One look has to end before the next begins. The error is ctx's, and then no row is judged.
func (c *Closer) Look(ctx context.Context, rows []Row, inquiries ...Inquiry) (Report, error) {
	if err := ctx.Err(); err != nil || len(rows)+len(inquiries) == 0 {
		return Report{}, err
	}
	readAt := c.o.Clock.Now()
	c.forgetKicks()
	c.mu.Lock()
	held, dialErr := maps.Clone(c.held), c.dialErr
	c.mu.Unlock()

	l := newLook(rows, inquiries, c.o.Servers)
	l.readAt = readAt
	if len(held) > 0 {
		survey := c.o.Clock.NewTimer(answerWait)
		defer survey.Stop()
		for _, conn := range held {
			defer l.survey(conn)()
		}
		for _, server := range l.asked {
			if conn := held[server]; conn != nil {
				c.ask(l, conn, server)
			} else {
				c.askOthers(l, held, server)
			}
		}
		c.await(ctx, l)
		again := false
		for _, server := range l.silent() {
			if held[server] != nil && len(held) > 1 {
				c.askOthers(l, held, server)
				again = true
			}
		}
		if again {
			c.await(ctx, l)
		}
		select {
		case <-survey.C():
		case <-ctx.Done():
		}
	}
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}
	report := l.end()
	report.Unheld, report.DialErr = c.without(held), dialErr
	c.mu.Lock()
	defer c.mu.Unlock()
	report.Replies, c.replies = c.replies, nil
	return report, nil
}

func (c *Closer) await(ctx context.Context, l *look) {
	ctx, cancel := c.o.Clock.WithTimeout(ctx, answerWait)
	defer cancel()
	for len(l.silent()) > 0 {
		select {
		case <-l.answered:
		case <-ctx.Done():
			return
		}
	}
}

func (c *Closer) askOthers(l *look, held map[string]*nats.Conn, server string) {
	for name, conn := range held {
		if name != server {
			c.ask(l, conn, server)
		}
	}
}

type question struct {
	Server     string `json:"server_name,omitempty"`
	ExactMatch bool   `json:"exact_match,omitempty"`
	User       string `json:"user,omitempty"`
	Auth       bool   `json:"auth,omitempty"`
	Limit      int    `json:"limit"`
}

func (q question) data() []byte {
	data, err := json.Marshal(q)
	if err != nil {
		panic(err)
	}
	return data
}

func (c *Closer) ask(l *look, conn *nats.Conn, server string) {
	c.spawn(func() {
		ctx, cancel := c.o.Clock.WithTimeout(context.Background(), answerLife)
		defer cancel()
		asked := c.o.Clock.Now()
		msg, err := conn.RequestWithContext(ctx, listSubject, question{Server: server, ExactMatch: true, User: l.user, Auth: true, Limit: math.MaxInt32}.data())
		if err == nil {
			c.take(l, conn, asked, msg.Data)
		}
	})
}

type answer struct {
	Server struct {
		Name string `json:"name"`
		ID   string `json:"id"`
	} `json:"server"`
	Data *struct {
		Now         time.Time    `json:"now"`
		Total       int          `json:"total"`
		Connections []connection `json:"connections"`
	} `json:"data"`
	Error *struct {
		Description string `json:"description"`
	} `json:"error"`
}

type connection struct {
	ID           uint64    `json:"cid"`
	Start        time.Time `json:"start"`
	User         string    `json:"authorized_user"`
	SignedInBy   string    `json:"issuer_key"`
	Tags         []string  `json:"tags"`
	PendingBytes int       `json:"pending_bytes"`
}

type connectionID struct {
	server string
	number uint64
}

func (c *Closer) take(l *look, conn *nats.Conn, asked time.Time, data []byte) {
	var a answer
	if json.Unmarshal(data, &a) != nil || a.Error != nil || a.Data == nil {
		return
	}
	stays := make([]bool, len(l.rows))
	for _, each := range a.Data.Connections {
		age := a.Data.Now.Sub(each.Start)
		unlabelled := c.lacksLabels(each)
		found := l.rowsOf(each, age, asked, unlabelled)
		if len(found) == 0 {
			continue
		}
		cut := Cut{Server: a.Server.Name, Connection: each.ID, User: each.User, Unlabelled: unlabelled, PendingBytes: each.PendingBytes}
		for _, i := range found {
			stays[i] = true
			cut.Rows = append(cut.Rows, l.rows[i])
		}
		if id := (connectionID{a.Server.ID, each.ID}); c.beginKick(id, asked) {
			c.spawn(func() { c.kick(conn, id, cut) })
		}
	}
	whole := len(a.Data.Connections) >= a.Data.Total
	c.reply(l.inquiries, a.Server.Name, whole, a.Data.Connections)
	l.take(a.Server.Name, whole, stays)
}

func (i Inquiry) user() string { return sessionUserPrefix + i.Session }

func (c *Closer) reply(inquiries []Inquiry, server string, whole bool, listed []connection) {
	present := make(map[string]bool, len(inquiries))
	for _, inquiry := range inquiries {
		present[inquiry.user()] = false
	}
	for _, each := range listed {
		if _, asked := present[each.User]; asked && each.SignedInBy != "" {
			present[each.User] = true
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, inquiry := range inquiries {
		if shown := present[inquiry.user()]; shown || whole && slices.Contains(inquiry.Servers, server) {
			c.replies = append(c.replies, Reply{Look: inquiry.Look, Question: inquiry.Question, Server: server, Present: shown})
		}
	}
}

func (c *Closer) lacksLabels(each connection) bool {
	return !slices.ContainsFunc(each.Tags, isLabel) && each.SignedInBy != "" &&
		(strings.HasPrefix(each.User, sessionUserPrefix) || slices.Contains(c.o.Services, each.User))
}

func isLabel(tag string) bool { return !natslevel.IsTag(tag) }

func (c *Closer) kick(conn *nats.Conn, id connectionID, cut Cut) {
	ctx, cancel := c.o.Clock.WithTimeout(context.Background(), kickWait)
	defer cancel()
	msg, err := conn.RequestWithContext(ctx, fmt.Sprintf(kickSubject, id.server), fmt.Appendf(nil, `{"cid":%d}`, id.number))
	c.endKick(id, err == nil)
	if err == nil {
		err = refusal(msg.Data)
	}
	if err != nil {
		cut.Err = fmt.Errorf("closer: %s did not end connection %d: %w", cut.Server, cut.Connection, err)
	}
	c.o.Cut(cut)
}

func refusal(data []byte) error {
	var a answer
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	if a.Error != nil {
		return errors.New(a.Error.Description)
	}
	return nil
}

func (c *Closer) beginKick(id connectionID, asked time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if answered, known := c.kicks[id]; known && (answered.IsZero() || asked.Before(answered)) {
		return false
	}
	c.kicks[id] = time.Time{}
	return true
}

func (c *Closer) endKick(id connectionID, answered bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if answered {
		c.kicks[id] = c.o.Clock.Now()
		return
	}
	delete(c.kicks, id)
}

func (c *Closer) forgetKicks() {
	c.mu.Lock()
	defer c.mu.Unlock()
	oldest := c.o.Clock.Now().Add(-answerLife)
	maps.DeleteFunc(c.kicks, func(_ connectionID, answered time.Time) bool { return !answered.IsZero() && answered.Before(oldest) })
}

type look struct {
	rows       []Row
	readAt     time.Time
	byLabel    map[string][]int
	predicates []int
	inquiries  []Inquiry
	user       string
	named      []string
	asked      []string
	answered   chan struct{}

	mu      sync.Mutex
	ended   bool
	whole   map[string]bool
	unnamed []string
	stays   []bool
}

func newLook(rows []Row, inquiries []Inquiry, servers []string) *look {
	l := &look{
		rows: slices.Clone(rows), byLabel: make(map[string][]int, len(rows)), inquiries: slices.Clone(inquiries), named: servers, asked: servers,
		answered: make(chan struct{}, 1), whole: make(map[string]bool, len(servers)), stays: make([]bool, len(rows)),
	}
	if len(rows) == 0 {
		l.asked = slices.DeleteFunc(slices.Clone(servers), func(server string) bool {
			return !slices.ContainsFunc(inquiries, func(inquiry Inquiry) bool { return slices.Contains(inquiry.Servers, server) })
		})
		if !slices.ContainsFunc(inquiries, func(inquiry Inquiry) bool { return inquiry.Session != inquiries[0].Session }) {
			l.user = inquiries[0].user()
		}
	}
	for i, row := range rows {
		if row.Holds == nil {
			l.byLabel[row.Label] = append(l.byLabel[row.Label], i)
		} else {
			l.predicates = append(l.predicates, i)
		}
	}
	return l
}

func (l *look) ageAt(i int, asked time.Time) time.Duration {
	readAt := l.rows[i].ReadAt
	if readAt.IsZero() {
		readAt = l.readAt
	}
	return l.rows[i].Age + asked.Sub(readAt)
}

func (l *look) rowsOf(each connection, age time.Duration, asked time.Time, unlabelled bool) []int {
	var found []int
	if unlabelled {
		for i := range l.rows {
			if age > l.ageAt(i, asked) {
				found = append(found, i)
			}
		}
		return found
	}
	if each.SignedInBy != "" && strings.HasPrefix(each.User, sessionUserPrefix) {
		for _, i := range l.predicates {
			if age > l.ageAt(i, asked) && l.rows[i].Holds(Connection{User: each.User, Labels: each.Tags}) {
				found = append(found, i)
			}
		}
	}
	for _, tag := range each.Tags {
		for _, i := range l.byLabel[tag] {
			if age > l.rows[i].Age {
				found = append(found, i)
			}
		}
	}
	return found
}

func (l *look) survey(conn *nats.Conn) (stop func()) {
	inbox := conn.NewInbox()
	sub, err := conn.Subscribe(inbox, func(msg *nats.Msg) {
		var a answer
		if json.Unmarshal(msg.Data, &a) == nil {
			l.heard(a.Server.Name)
		}
	})
	if err != nil {
		return func() {}
	}
	_ = conn.PublishRequest(listSubject, inbox, question{Limit: 1}.data())
	return func() { _ = sub.Unsubscribe() }
}

func (l *look) heard(server string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !slices.Contains(l.named, server) && !slices.Contains(l.unnamed, server) {
		l.unnamed = append(l.unnamed, server)
	}
}

func (l *look) take(server string, whole bool, stays []bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ended {
		return
	}
	for i, stay := range stays {
		l.stays[i] = l.stays[i] || stay
	}
	if whole {
		l.whole[server] = true
		select {
		case l.answered <- struct{}{}:
		default:
		}
	}
}

func (l *look) silent() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.silentLocked()
}

func (l *look) silentLocked() []string {
	return slices.DeleteFunc(slices.Clone(l.asked), func(server string) bool { return l.whole[server] })
}

func (l *look) end() Report {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ended = true
	report := Report{States: make([]State, len(l.rows)), Silent: l.silentLocked(), Unnamed: slices.Sorted(slices.Values(l.unnamed))}
	for i, row := range l.rows {
		switch {
		case len(report.Silent) > 0:
			report.States[i] = ServerSilent
		case len(report.Unnamed) > 0:
			report.States[i] = ServerUnnamed
		case l.stays[i]:
			report.States[i] = ConnectionStays
		case row.Age < settle:
			report.States[i] = Waiting
		default:
			report.States[i] = Finished
		}
	}
	return report
}
