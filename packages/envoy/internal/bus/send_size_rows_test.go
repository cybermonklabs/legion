package bus

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sendSizeMaxPayload is the max payload of the server the size rows start: far under the 1 MiB
// default, so a body one byte past it is 64 KiB.
const sendSizeMaxPayload = 64 << 10

// What the size rows send on. The stored topic is one the stream captures, so a publish on it takes
// JetStream; the core topic is a role lane, which takes core NATS; the handoff subject is a Legion
// subject the stream captures, of the kind PublishRetained stores raw bytes on.
const (
	sendSizeStoredTopic = DispatchTopicPrefix + "size-rows"
	sendSizeCoreTopic   = contracts.RoleTopicPrefix + "size-rows"
	sendSizeRole        = "size-rows"
	sendSizeSession     = "ses_size_rows"
	sendSizeHandoff     = "notifications.legion.size-rows.agents." + sendSizeSession
	sendSizeDedupeKey   = "dispatch-size-rows"
)

// sendSizeEnvelope is an envelope on topic carrying payload, of source dispatch, so a publish on its
// own topic stores it under a message id (DedupeKeyNamesTheUpstreamEvent).
func sendSizeEnvelope(topic, payload string) contracts.Envelope {
	return contracts.Envelope{
		EventID:        "event",
		Source:         "dispatch",
		SourceEventID:  "source-event",
		Topic:          topic,
		DedupeKey:      sendSizeDedupeKey,
		IssuedAt:       1_800_000_000_000,
		PayloadSummary: "a send measured against the max payload",
		Payload:        payload,
		TraceID:        "trace",
	}
}

// sendSizeRig is what every size row sends through: a client owning the stream and a session
// consumers' handle, both reconnecting to a server that is gone, a publish window pinned to the
// client's connection before that connection was lost, and a context that ended before any row
// began.
type sendSizeRig struct {
	client    *Client
	consumers *SessionConsumers
	window    *window
	ended     context.Context
}

// newSendSizeRig starts a server of its own with a max payload of sendSizeMaxPayload, connects the
// client and the session consumers' handle to it, pins a window by storing a small envelope
// through it, and then stops the server. It returns once nats.go has reported the pinned
// connection lost (lifeEnded) and both connections are reconnecting, which they go on doing for
// good (MaxReconnect -1) to a server that never comes back.
func newSendSizeRig(t *testing.T) *sendSizeRig {
	t.Helper()
	server, url := testnats.StartConfig(t, "max_payload: "+strconv.Itoa(sendSizeMaxPayload)+"\njetstream {}\n", []string{"-js"}, true)
	client, err := ConnectOwningStream([]string{url}, WithName(t.Name()))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(client.Close)
	consumers, err := ConnectSessionConsumers([]string{url}, 0, nil, WithName(t.Name()+"-session-consumers"))
	if err != nil {
		t.Fatalf("connect the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	for _, conn := range []*nats.Conn{client.Connection(), consumers.client.Connection()} {
		if got := conn.MaxPayload(); got != sendSizeMaxPayload {
			t.Fatalf("UNKNOWN: a connection to the server reads a max payload of %d, want the configured %d", got, sendSizeMaxPayload)
		}
	}

	pinned := client.WindowUntil(nil).(*window)
	var stored error
	testwait.Returns(t, "control: the window's first send, a small envelope, to answer", func() {
		stored = <-pinned.PublishAsync(sendSizeEnvelope(sendSizeStoredTopic, "p"))
	})
	if stored != nil {
		t.Fatalf("control: the window's first send of a small envelope: %v, want it stored", stored)
	}
	lost := pinned.lifeEnded()
	if lost == nil {
		t.Fatal("UNKNOWN: the window's first send left it pinned to no connection")
	}

	server.Stop(t)
	testwait.Receive(t, "nats.go's report that the window's pinned connection was lost", lost)
	testwait.Until(t, "both connections to reconnect to the stopped server", func() (string, bool) {
		owner, relay := client.Connection().Status(), consumers.client.Connection().Status()
		return fmt.Sprintf("the client's %v, the session consumers' %v", owner, relay),
			owner == nats.RECONNECTING && relay == nats.RECONNECTING
	})
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	return &sendSizeRig{client: client, consumers: consumers, window: pinned, ended: ended}
}

// sendSizeRow is one row of TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext.
type sendSizeRow struct {
	// method is the send the row asks, named as TestEverySendMethodHasASizeRow lists the package's
	// sends: its receiver's type, a dot and its name. That test reads it from this file's source,
	// so it is a string literal in every row.
	method string
	// how says how the row asks the method and under what conditions.
	how string
	// send hands the method body: an envelope's payload, or the data itself for a send of bytes of
	// the caller's own.
	send func(rig *sendSizeRig, body string) error
	// condition is what a send under the row's conditions answers once it is past any size check:
	// ErrReconnecting from its wait for a connection, which an ended context ends at once and the
	// send's own bound ends for a send that takes none, or ErrUnavailable from a window whose
	// pinned connection was lost.
	condition error
}

// sendSizeRows are the sends a caller's payload reaches, one row for each method of the package
// that carries one, and one for each transport or entry where a method has two.
var sendSizeRows = []sendSizeRow{
	{method: "Client.Publish", how: "with no context of its own, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		return rig.client.Publish(sendSizeEnvelope(sendSizeStoredTopic, body))
	}},
	{method: "Client.PublishWithin", how: "its context ended, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		return rig.client.PublishWithin(rig.ended, sendSizeEnvelope(sendSizeStoredTopic, body))
	}},
	{method: "Client.PublishReportingDuplicate", how: "with no context of its own, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishReportingDuplicate(sendSizeEnvelope(sendSizeStoredTopic, body))
		return err
	}},
	{method: "Client.PublishReportingDuplicateWithin", how: "its context ended, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishReportingDuplicateWithin(rig.ended, sendSizeEnvelope(sendSizeStoredTopic, body))
		return err
	}},
	{method: "Client.PublishStoredAck", how: "on a role's kept lane, its context ended, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishStoredAck(rig.ended, KeptRoleSubject(sendSizeRole), sendSizeEnvelope(sendSizeCoreTopic, body), KeptMsgID(sendSizeDedupeKey, sendSizeRole))
		return err
	}},
	{method: "Client.PublishStoredAs", how: "on a role's kept lane, its context ended, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		return rig.client.PublishStoredAs(rig.ended, KeptRoleSubject(sendSizeRole), sendSizeEnvelope(sendSizeCoreTopic, body), KeptMsgID(sendSizeDedupeKey, sendSizeRole))
	}},
	{method: "Client.PublishCursorAt", how: "raw data on a role's drain cursor, its context ended, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishCursorAt(rig.ended, KeptRoleCursorSubject(sendSizeRole), []byte(body), 0)
		return err
	}},
	{method: "Client.PublishRetained", how: "raw data on a Legion subject, its context ended, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishRetained(rig.ended, sendSizeHandoff, []byte(body), sendSizeDedupeKey+".handoff")
		return err
	}},
	{method: "Client.PublishCoreContext", how: "on a role lane, its context ended, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		return rig.client.PublishCoreContext(rig.ended, sendSizeCoreTopic, sendSizeEnvelope(sendSizeCoreTopic, body))
	}},
	{method: "Client.StartRequestStoredTo", how: "a forward with a window of no time, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		holder := contracts.LegacyAgentSubject(sendSizeSession)
		forward, err := rig.client.StartRequestStoredTo(holder, sendSizeEnvelope(sendSizeCoreTopic, body), ForwardMsgID(sendSizeDedupeKey, holder), 0)
		if err == nil {
			_, err = forward.Wait()
		}
		return err
	}},
	{method: "Client.PublishEachWithin", how: "its context ended, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		return rig.client.PublishEachWithin(rig.ended, sendSizeEnvelope(sendSizeStoredTopic, body), nil)
	}},
	{method: "Client.PublishAckWithin", how: "its context ended, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishAckWithin(rig.ended, sendSizeEnvelope(sendSizeStoredTopic, body))
		return err
	}},
	{method: "Client.PublishAckOn", how: "on JetStream, its context ended, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishAckOn(rig.ended, sendSizeEnvelope(sendSizeStoredTopic, body), true)
		return err
	}},
	{method: "Client.PublishAckOn", how: "on core NATS, its context ended, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		_, err := rig.client.PublishAckOn(rig.ended, sendSizeEnvelope(sendSizeCoreTopic, body), false)
		return err
	}},
	{method: "window.send", how: "through PublishAsync, its window's connection lost since its first send", condition: ErrUnavailable, send: func(rig *sendSizeRig, body string) error {
		return <-rig.window.PublishAsync(sendSizeEnvelope(sendSizeStoredTopic, body))
	}},
	{method: "window.send", how: "through PublishStoredAsync, its window's connection lost since its first send", condition: ErrUnavailable, send: func(rig *sendSizeRig, body string) error {
		return <-rig.window.PublishStoredAsync(KeptRoleSubject(sendSizeRole), sendSizeEnvelope(sendSizeCoreTopic, body), KeptMsgID(sendSizeDedupeKey, sendSizeRole))
	}},
	{method: "window.request", how: "through Request, its window's connection lost since its first send", condition: ErrUnavailable, send: func(rig *sendSizeRig, body string) error {
		holder := contracts.LegacyAgentSubject(sendSizeSession)
		return <-rig.window.Request(holder, sendSizeEnvelope(sendSizeCoreTopic, body), RequestOptions{MsgID: ForwardMsgID(sendSizeDedupeKey, holder)})
	}},
	{method: "SessionConsumers.Publish", how: "a relay frame, its context ended, its server gone", condition: ErrReconnecting, send: func(rig *sendSizeRig, body string) error {
		return rig.consumers.Publish(rig.ended, &nats.Msg{Subject: DeliverSubject(sendSizeSession), Data: []byte(body)})
	}},
}

// Every send a caller's payload reaches refuses a message past the server's max payload as
// ErrTooLarge before it waits for its connection or reads its context. nats.go refuses such a
// message itself (nats.ErrMaxPayload, which refused names), but only on the send, after the wait
// for a reconnect and after a JetStream publish has read its context or a core publish was refused
// on an ended one (publishConfirmed), so a message the bus can never send was answered as a bus
// that did not answer whenever the caller's time had run out or the connection was down.
//
// Each row asks one send (sendSizeRows) under conditions that answer it before nats.go is reached:
// the server is stopped once every connection is up, so each connection reconnects to nothing,
// and every context a send takes has already ended. A send that reads that context or waits for
// its connection is answered ErrReconnecting (reconnectWaitEnded): at once for an ended context,
// and at the client's own bound (publishBound) for Publish and PublishReportingDuplicate, which
// take none, as a forward's window of no time ends StartRequestStoredTo's wait at once. A publish
// window's sends were pinned to the connection before it was lost, so a send past the window's
// own checks is answered ErrUnavailable by its pin's check (window.current), and nats.go is never
// asked. So only a size check made before those waits and reads answers ErrTooLarge. Each send is
// asked a body past the bound by itself: the server takes 64 KiB, so no body is larger than that
// and a byte. The control of each row is the same send of a small body under the same
// conditions: it is answered by them, and not as too large, so a check that refused every send
// cannot pass. Each send runs on a goroutine of its own under the shared give-up
// (testwait.Returns), and the rows run beside each other, so the two that wait out publishBound
// wait together. TestEverySendMethodHasASizeRow holds the rows to the package's send methods.
func TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext(t *testing.T) {
	t.Parallel()
	rig := newSendSizeRig(t)
	past := strings.Repeat("p", sendSizeMaxPayload+1)
	for _, row := range sendSizeRows {
		t.Run(row.method+" "+row.how, func(t *testing.T) {
			t.Parallel()
			var err error
			testwait.Returns(t, row.method+" of a body past the max payload to answer", func() { err = row.send(rig, past) })
			if !errors.Is(err, ErrTooLarge) {
				t.Errorf("%s of a body of %d bytes, past the server's max payload of %d by itself, %s: %v, want ErrTooLarge before the send waits for its connection or reads its context",
					row.method, len(past), sendSizeMaxPayload, row.how, err)
			}
			var control error
			testwait.Returns(t, "control: "+row.method+" of a small body to answer", func() { control = row.send(rig, "p") })
			if !errors.Is(control, row.condition) || errors.Is(control, ErrTooLarge) {
				t.Errorf("control: %s of a small body, %s: %v, want %v, the send's own answer to that, and not ErrTooLarge",
					row.method, row.how, control, row.condition)
			}
		})
	}
}

// sendSizeKept are the send methods TestEverySendMethodHasASizeRow lists that need no row of
// TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext, each with why.
var sendSizeKept = map[string]string{
	"Rooms.Publish": "a room body is sealed before it is sent, and Rooms keeps a size check of its own for the sealed body: " +
		"prepareSend (rooms.go:326) refuses a body past the server's max payload less the seal's overhead (roomOverhead) as ErrTooLarge before anything is sent, " +
		"and Publish waits for no connection and takes no context",
	"Rooms.Request": "a room request's body is sealed as a room publish's is, and the same check of its own, " +
		"prepareSend (rooms.go:326), refuses a body past the server's max payload less the seal's overhead as ErrTooLarge before the request subscribes its reply or sends anything",
	"Client.PublishKeptCopyExpiry": "its payload is the listener's own notice, a KeptCopyExpiry of fixed fields it encodes itself (kept_expiry.go:265), never a caller's message",
	"Client.PublishTakesJetStream": "it sends nothing: it judges which transport a publish of a topic takes (publish_transport.go:38)",
	"Client.RequestWait":           "it sends nothing: it answers the client's WithRequestWait wait (nats.go:1783)",
	"Client.RequestCore": "its payload is the client's own: a request with no body, carrying only the header its one caller, " +
		"the listener's connection probe, builds (stored.go:438; cmd/listener/connection_probe.go's Envoy-Probe header)",
}

// The send methods of the package are every exported method of *Client, *SessionConsumers and
// *Rooms whose name starts Publish, StartRequest or Request, and the two sends of a publish window,
// window.send and window.request, which its PublishAsync, PublishStoredAsync and Request go
// through. Each has a row of
// TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext (sendSizeRows,
// read from this file's source, so the names are the table's data), or is on the kept list
// (sendSizeKept) with the reason it needs none. A row, or a kept entry, naming a method the
// package does not have fails too, so neither list outlives a method.
//
// The method of each row must also reach the size check: its body, or a function or method of
// this package it calls, followed through direct calls, calls checkSend or TooLargeToPublish. A
// call is followed when it is a call of a function of the package, or of a method on the
// caller's receiver or on a field of it, or of a field of a field, whose type the package
// declares; a call on a local, on a value of another package's type or on a call's result is not.
// That is a reach, not a proof that every path through the method checks: the rows of the test
// above prove the order on each path they ask. The control is the same walk finding the wait
// each row's send makes, Client.ensureConnWithContext or window.pinToSend, so a walk that finds no
// size check has followed the method's calls and found none, rather than lost them.
func TestEverySendMethodHasASizeRow(t *testing.T) {
	t.Parallel()
	source := readSendSizeSource(t)
	rows := sendSizeRowsInSource(t)
	var ran []string
	for _, row := range sendSizeRows {
		ran = append(ran, row.method)
	}
	if !slices.Equal(rows, ran) {
		t.Fatalf("UNKNOWN: the source's sendSizeRows names %q, the table the size rows run names %q", rows, ran)
	}

	sends := source.sends()
	listed := map[string]bool{}
	for _, send := range sends {
		listed[send] = true
	}
	rowed := map[string]bool{}
	for _, method := range rows {
		rowed[method] = true
		if !listed[method] {
			t.Errorf("a row asks %s, which is no send method of the package (%q)", method, sends)
		}
	}
	for method, why := range sendSizeKept {
		if !listed[method] {
			t.Errorf("the kept list holds %s (%s), which is no send method of the package (%q)", method, why, sends)
		}
		if rowed[method] {
			t.Errorf("%s has a row and is on the kept list too (%s)", method, why)
		}
	}
	sizeCheck := func(_, name string) bool { return name == "checkSend" || name == "TooLargeToPublish" }
	wait := func(key, _ string) bool { return key == "Client.ensureConnWithContext" || key == "window.pinToSend" }
	for _, send := range sends {
		if _, kept := sendSizeKept[send]; kept {
			continue
		}
		switch {
		case !rowed[send]:
			t.Errorf("%s has no row in TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext and is not on the kept list (sendSizeKept) with its reason", send)
		case !source.reaches(send, wait):
			t.Errorf("control: the walk from %s reaches neither Client.ensureConnWithContext nor window.pinToSend, the waits its row's send makes, so it did not follow the method's calls", send)
		case !source.reaches(send, sizeCheck):
			t.Errorf("%s reaches no size check: neither its body nor a function or method of this package it calls, followed through direct calls, calls checkSend or TooLargeToPublish", send)
		}
	}
}

// sendSizeRowsInSource reads the method of each row of sendSizeRows from this file's source, where
// each is a string literal.
func sendSizeRowsInSource(t *testing.T) []string {
	t.Helper()
	const name = "send_size_rows_test.go"
	file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, ident := range value.Names {
				if ident.Name != "sendSizeRows" || i >= len(value.Values) {
					continue
				}
				table, ok := value.Values[i].(*ast.CompositeLit)
				if !ok {
					t.Fatalf("UNKNOWN: %s's sendSizeRows is no composite literal", name)
				}
				var methods []string
				for _, element := range table.Elts {
					methods = append(methods, sendSizeRowMethod(t, element))
				}
				return methods
			}
		}
	}
	t.Fatalf("UNKNOWN: %s declares no sendSizeRows", name)
	return nil
}

// sendSizeRowMethod is the method field of one row of sendSizeRows as its source writes it.
func sendSizeRowMethod(t *testing.T, element ast.Expr) string {
	t.Helper()
	row, ok := element.(*ast.CompositeLit)
	if !ok {
		t.Fatalf("UNKNOWN: a row of sendSizeRows is no composite literal: %T", element)
	}
	for _, field := range row.Elts {
		pair, ok := field.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := pair.Key.(*ast.Ident); !ok || key.Name != "method" {
			continue
		}
		literal, ok := pair.Value.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			t.Fatalf("UNKNOWN: a row of sendSizeRows names its method by no string literal: %T", pair.Value)
		}
		method, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Fatalf("UNKNOWN: unquote the method %s of a row of sendSizeRows: %v", literal.Value, err)
		}
		return method
	}
	t.Fatal("UNKNOWN: a row of sendSizeRows names no method")
	return ""
}

// sendSizeSource is the package's non-test source as TestEverySendMethodHasASizeRow walks it: each
// function by its name and each method by its receiver's type and its name (Client.Publish), and
// the type of each field of a struct the package declares, by the struct and the field, where that
// type is named by an identifier.
type sendSizeSource struct {
	funcs  map[string]sendSizeFunc
	fields map[string]map[string]string
}

// sendSizeFunc is one function or method of the package: its declaration, and for a method its
// receiver's name and type.
type sendSizeFunc struct {
	decl           *ast.FuncDecl
	recv, recvType string
}

// readSendSizeSource parses the package's non-test files, the ones go build compiles here.
func readSendSizeSource(t *testing.T) sendSizeSource {
	t.Helper()
	pkg, err := build.ImportDir(".", 0)
	if err != nil {
		t.Fatalf("list the package's files: %v", err)
	}
	source := sendSizeSource{funcs: map[string]sendSizeFunc{}, fields: map[string]map[string]string{}}
	fset := token.NewFileSet()
	for _, name := range slices.Concat(pkg.GoFiles, pkg.CgoFiles) {
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				fn := sendSizeFunc{decl: decl}
				key := decl.Name.Name
				if decl.Recv != nil && len(decl.Recv.List) == 1 {
					receiver := decl.Recv.List[0]
					fn.recvType = sendSizeNamedType(receiver.Type)
					if len(receiver.Names) == 1 {
						fn.recv = receiver.Names[0].Name
					}
					key = fn.recvType + "." + key
				}
				source.funcs[key] = fn
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					typeSpec, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					structType, ok := typeSpec.Type.(*ast.StructType)
					if !ok {
						continue
					}
					fields := map[string]string{}
					for _, field := range structType.Fields.List {
						named := sendSizeNamedType(field.Type)
						if named == "" {
							continue
						}
						if len(field.Names) == 0 {
							fields[named] = named
						}
						for _, fieldName := range field.Names {
							fields[fieldName.Name] = named
						}
					}
					source.fields[typeSpec.Name.Name] = fields
				}
			}
		}
	}
	if len(source.funcs) == 0 {
		t.Fatalf("UNKNOWN: the package's files %q declare no function", pkg.GoFiles)
	}
	return source
}

// sendSizeNamedType is the identifier that names the type expr writes, through a pointer and type
// arguments (Client for *Client), and "" for any other type (another package's, a map, a func).
func sendSizeNamedType(expr ast.Expr) string {
	for {
		switch e := expr.(type) {
		case *ast.StarExpr:
			expr = e.X
		case *ast.IndexExpr:
			expr = e.X
		case *ast.IndexListExpr:
			expr = e.X
		case *ast.Ident:
			return e.Name
		default:
			return ""
		}
	}
}

// sends lists the package's send methods, as TestEverySendMethodHasASizeRow says, sorted.
func (s sendSizeSource) sends() []string {
	var sends []string
	for key, fn := range s.funcs {
		name := fn.decl.Name.Name
		switch fn.recvType {
		case "Client", "SessionConsumers", "Rooms":
			if ast.IsExported(name) && (strings.HasPrefix(name, "Publish") || strings.HasPrefix(name, "StartRequest") || strings.HasPrefix(name, "Request")) {
				sends = append(sends, key)
			}
		case "window":
			if name == "send" || name == "request" {
				sends = append(sends, key)
			}
		}
	}
	slices.Sort(sends)
	return sends
}

// reaches reports whether the function or method from, or one it reaches through direct calls of
// the package's own, calls something found accepts. found is handed the callee's key, as funcs
// keys it (window.pinToSend), or "" for a call the walk cannot place, and the name the call
// itself writes (pinToSend).
func (s sendSizeSource) reaches(from string, found func(key, name string) bool) bool {
	seen := map[string]bool{from: true}
	next := []string{from}
	for len(next) > 0 {
		fn, ok := s.funcs[next[0]]
		next = next[1:]
		if !ok || fn.decl.Body == nil {
			continue
		}
		hit := false
		ast.Inspect(fn.decl.Body, func(node ast.Node) bool {
			if hit {
				return false
			}
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			key, name := s.callee(fn, call.Fun)
			if found(key, name) {
				hit = true
				return false
			}
			if _, declared := s.funcs[key]; declared && !seen[key] {
				seen[key] = true
				next = append(next, key)
			}
			return true
		})
		if hit {
			return true
		}
	}
	return false
}

// callee is the key and the name of what fun calls: a function of the package by its name, and a
// method on caller's receiver, or on a field of it whose type the package declares, by that type
// and the method's name. Any other call has the key "".
func (s sendSizeSource) callee(caller sendSizeFunc, fun ast.Expr) (key, name string) {
	switch f := fun.(type) {
	case *ast.IndexExpr:
		return s.callee(caller, f.X)
	case *ast.IndexListExpr:
		return s.callee(caller, f.X)
	case *ast.ParenExpr:
		return s.callee(caller, f.X)
	case *ast.Ident:
		return f.Name, f.Name
	case *ast.SelectorExpr:
		if typ := s.typeOf(caller, f.X); typ != "" {
			return typ + "." + f.Sel.Name, f.Sel.Name
		}
		return "", f.Sel.Name
	}
	return "", ""
}

// typeOf is the type the package declares that expr has, where the walk can tell it: caller's
// receiver, and a field of an expression whose type it can tell.
func (s sendSizeSource) typeOf(caller sendSizeFunc, expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.ParenExpr:
		return s.typeOf(caller, e.X)
	case *ast.StarExpr:
		return s.typeOf(caller, e.X)
	case *ast.Ident:
		if caller.recv != "" && caller.recv != "_" && e.Name == caller.recv {
			return caller.recvType
		}
	case *ast.SelectorExpr:
		if outer := s.typeOf(caller, e.X); outer != "" {
			return s.fields[outer][e.Sel.Name]
		}
	}
	return ""
}
