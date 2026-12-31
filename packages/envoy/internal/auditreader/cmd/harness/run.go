package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/auditreader"
	"github.com/cybermonklabs/legion/packages/envoy/internal/auditreader/audithub"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

type run struct {
	out           string
	services      []config.NATSService
	outage, after time.Duration
	reader        []string
	timing        auditreader.Timing
	stores        string
	limit         time.Duration

	steps    *stepLog
	hub      *audithub.Hub
	observer *audithub.Observer
}

var kinds = []config.NATSServiceKind{
	config.NATSWebhookListener, config.NATSDispatch, config.NATSListener,
	config.NATSAuditRead, config.NATSAuditDrill, config.NATSAuditDrillControl,
}

func parseServices(raw string) ([]config.NATSService, error) {
	var entries []string
	for _, entry := range strings.Fields(raw) {
		parts := strings.SplitN(entry, "=", 3)
		entries = append(entries, strings.Join(parts[:min(len(parts), 2)], "="))
	}
	listed, err := config.ParseNATSServices(strings.Join(entries, " "), boot.Settings{})
	if err != nil {
		return nil, fmt.Errorf("--services: %w", err)
	}
	var services []config.NATSService
	for _, kind := range kinds {
		of := slices.DeleteFunc(slices.Clone(listed), func(s config.NATSService) bool { return s.Kind != kind })
		if len(of) != 1 {
			return nil, fmt.Errorf("--services lists %d entries of the kind %s, and the harness connects as one", len(of), kind)
		}
		services = append(services, of[0])
	}
	return services, nil
}

const marker = "AUDIT_HARNESS_BODY_MARKER"

const outageStream = "AUDIT_HARNESS_DURING_A_STOP"

const (
	lackedStream   = "AUDIT_HARNESS_MISSING"
	absentConsumer = "AUDIT_HARNESS_NO_CONSUMER"
	messageGet     = "$JS.API.STREAM.MSG.GET."
)

type identity struct {
	user   string
	as     nats.Option
	stream string
	lacks  []lack
}

type lack struct {
	request, stream string
	body            []byte
}

func infoOf(streams ...string) (lacks []lack) {
	for _, stream := range streams {
		lacks = append(lacks, lack{request: "$JS.API.STREAM.INFO." + stream, stream: stream})
	}
	return lacks
}

func consumerInfo(stream string) lack {
	return lack{request: "$JS.API.CONSUMER.INFO." + stream + "." + absentConsumer, stream: stream}
}

func consumerCreate(stream string) lack {
	return lack{
		request: "$JS.API.CONSUMER.CREATE." + stream + "." + absentConsumer, stream: stream,
		body: encoded(map[string]any{"stream_name": stream, "config": map[string]any{"name": absentConsumer, "description": marker, "ack_policy": "explicit"}}),
	}
}

func (r *run) lacksOf(user string) []lack {
	switch user {
	case r.service(config.NATSDispatch).Name():
		return append(infoOf(lackedStream, lackedStream), consumerCreate(lackedStream), lack{request: messageGet + lackedStream, stream: lackedStream, body: encoded(map[string]any{"seq": 1})}, consumerInfo(lackedStream))
	case r.service(config.NATSListener).Name():
		return infoOf(lackedStream, "missing-store-drill", "missing-store-drill-x", "x-missing-store-drill", "MISSING-STORE-DRILL")
	case r.service(config.NATSWebhookListener).Name(), audithub.StaticPublic("gke"), audithub.StaticPublic("dispatch"):
		return infoOf(lackedStream)
	}
	return nil
}

func (r *run) writer(user, label string, as nats.Option) identity {
	return identity{user: user, as: as, stream: "AUDIT_HARNESS_" + label, lacks: r.lacksOf(user)}
}

func (i identity) grant(others ...string) natsgrant.Permissions {
	grant := scratchGrant(append(others, i.stream)...)
	grant.Publish = append(grant.Publish, consumerInfo(i.stream).request)
	for _, each := range i.lacks {
		grant.Publish = append(grant.Publish, each.request)
	}
	return grant
}

func scratchGrant(streams ...string) natsgrant.Permissions {
	grant := natsgrant.Permissions{Subscribe: []string{"_INBOX.>"}}
	for _, stream := range streams {
		for _, verb := range []string{"CREATE", "UPDATE", "SNAPSHOT", "DELETE", "RESTORE"} {
			grant.Publish = append(grant.Publish, "$JS.API.STREAM."+verb+"."+stream)
		}
		grant.Publish = append(grant.Publish, "$JS.SNAPSHOT.ACK."+stream+".>", "$JS.SNAPSHOT.RESTORE."+stream+".>")
	}
	return grant
}

func (r *run) service(kind config.NATSServiceKind) config.NATSService {
	return r.services[slices.Index(kinds, kind)]
}

func (r *run) do(ctx context.Context, stdout io.Writer) (err error) {
	if err := os.MkdirAll(r.out, 0o755); err != nil {
		return err
	}
	file, err := os.Create(filepath.Join(r.out, "steps.jsonl"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	r.steps = &stepLog{out: io.MultiWriter(stdout, file)}
	r.steps.write(step{Step: "version", NATSServer: natsserver.VERSION})
	r.steps.write(step{Step: "marker", Text: marker})
	r.steps.keys()

	var writers []identity
	settings := audithub.Settings{Services: r.services, Granted: map[string]natsgrant.Permissions{}, Static: []testnats.StaticUser{audithub.Flow(), audithub.ObserverUser()}}
	for i, kind := range []config.NATSServiceKind{config.NATSWebhookListener, config.NATSDispatch, config.NATSListener} {
		service := r.service(kind)
		of := r.writer(service.Name(), string(kind), func(o *nats.Options) error { return r.hub.AsService(service)(o) })
		settings.Granted[of.user] = of.grant(outageStream)
		static := r.writer(audithub.StaticPublic(staticUsers[i]), "static-"+staticUsers[i], audithub.AsStatic(staticUsers[i]))
		grant := static.grant()
		settings.Static = append(settings.Static, testnats.StaticUser{NKey: static.user, Publish: grant.Publish, Subscribe: grant.Subscribe})
		writers = append(writers, of, static)
	}
	if settings.Dir, err = os.MkdirTemp(r.stores, "audit-harness-"); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(settings.Dir)) }()
	for i := range audithub.Servers {
		r.steps.write(step{Step: "start", Server: audithub.Name(i)})
	}
	if err := r.within(ctx, startLimits, func(ctx context.Context) error {
		r.hub, err = audithub.Start(ctx, settings)
		return err
	}); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.ends("the hub", r.hub.Close)) }()
	stopAsking, err := r.hub.KeepAsking()
	if err != nil {
		return err
	}
	defer stopAsking()
	if err := r.within(ctx, 1, func(ctx context.Context) error {
		r.observer, err = r.hub.Observe(ctx)
		return err
	}); err != nil {
		return err
	}
	defer r.observer.Close()

	var readers []*instance
	defer func() {
		for _, reader := range readers {
			err = errors.Join(err, r.stop(reader))
		}
	}()
	for i, name := range []string{"a", "b"} {
		reader, err := r.startReader(ctx, name, i, settings.Dir)
		if err != nil {
			return err
		}
		readers = append(readers, reader)
	}
	if err := r.await(ctx, readers); err != nil {
		return err
	}
	for i, writer := range writers {
		if err := r.writes(ctx, writer, i%audithub.Servers); err != nil {
			return err
		}
	}
	for _, kind := range []config.NATSServiceKind{config.NATSAuditDrillControl, config.NATSAuditDrill} {
		if err := r.drill(ctx, kind); err != nil {
			return err
		}
	}
	for i, writer := range writers {
		if err := r.lacking(ctx, writer, i%audithub.Servers); err != nil {
			return err
		}
	}
	if err := r.awaitLines(ctx, r.expected(), readers); err != nil {
		return err
	}
	if err := r.oneServerDown(ctx, readers); err != nil {
		return err
	}
	if err := r.await(ctx, readers); err != nil {
		return err
	}
	if err := r.allServersDown(ctx, readers); err != nil {
		return err
	}
	return errors.Join(sleep(ctx, r.after), r.steps.err)
}

type instance struct {
	name    string
	address string
	cancel  context.CancelFunc
	exited  chan int
	files   []*os.File
	lines   *lineFile
}

const tokenLife = time.Hour

func connectionOf(name string) string { return "envoy-audit-reader " + name }

func (r *run) startReader(ctx context.Context, name string, server int, dir string) (*instance, error) {
	token := filepath.Join(dir, name+".token")
	if err := os.WriteFile(token, []byte(r.hub.Token(r.service(config.NATSAuditRead), tokenLife)), 0o600); err != nil {
		return nil, err
	}
	lines, err := os.Create(filepath.Join(r.out, name+".jsonl"))
	if err != nil {
		return nil, err
	}
	log, err := os.Create(filepath.Join(r.out, name+".log"))
	if err != nil {
		return nil, errors.Join(err, lines.Close())
	}
	ctx, cancel := context.WithCancel(ctx)
	reader := &instance{name: name, cancel: cancel, exited: make(chan int, 1), files: []*os.File{lines, log}, lines: &lineFile{instance: name, out: lines}}
	listening := make(chan string, 1)
	command := auditreader.Command{Stdout: reader.lines, Stderr: log, Timing: r.timing, Listening: func(address string) { listening <- address }}
	args := append(slices.Clone(r.reader), "--servers", strings.Join(r.hub.URLs(server), ","), "--service-token-file", token, "--replica", name, "--listen", "127.0.0.1:0")
	go func() { reader.exited <- command.Run(ctx, args) }()
	select {
	case reader.address = <-listening:
		return reader, nil
	case code := <-reader.exited:
		cancel()
		return nil, fmt.Errorf("the reader %s exited with %d at its start; %s says why", name, code, log.Name())
	}
}

const (
	startLimits = 3
	readyLimits = 6
)

func (r *run) within(ctx context.Context, limits int, do func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(limits)*r.limit)
	defer cancel()
	return do(ctx)
}

func (r *run) ends(what string, do func()) error {
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		do()
	}()
	select {
	case <-ended:
		return nil
	case <-time.After(r.limit):
		return fmt.Errorf("%s did not stop within %s", what, r.limit)
	}
}

func (r *run) stop(i *instance) error {
	i.cancel()
	var code int
	if err := r.ends("the reader "+i.name, func() { code = <-i.exited }); err != nil {
		return err
	}
	var err error
	if code != 0 {
		err = fmt.Errorf("the reader %s exited with %d", i.name, code)
	}
	for _, file := range i.files {
		err = errors.Join(err, file.Close())
	}
	return err
}

type lineFile struct {
	instance string
	out      io.Writer
}

func (l *lineFile) Write(line []byte) (int, error) {
	err := json.NewEncoder(l.out).Encode(struct {
		Received time.Time `json:"received"`
		Instance string    `json:"instance"`
		Line     string    `json:"line"`
	}{time.Now().UTC(), l.instance, strings.TrimSuffix(string(line), "\n")})
	return len(line), err
}

func (r *run) await(ctx context.Context, readers []*instance) error {
	return r.within(ctx, readyLimits, func(ctx context.Context) error {
		for _, reader := range readers {
			for {
				why := r.unready(ctx, reader)
				if why == "" {
					break
				}
				if err := sleep(ctx, 100*time.Millisecond); err != nil {
					return fmt.Errorf("the reader %s did not get ready within %s, and said last: %s: %w", reader.name, readyLimits*r.limit, why, err)
				}
			}
			r.steps.write(step{Step: "ready", Instances: []string{reader.name}, Server: strings.Join(r.hub.ClientsOf(connectionOf(reader.name)), ",")})
		}
		return nil
	})
}

type request struct{ user, subject string }

func (r request) String() string { return r.subject + " by " + r.user }

func streamRequest(verb, stream string) string {
	return "$JS.API.STREAM." + strings.ToUpper(verb) + "." + stream
}

func requestOf(event natsserver.JSAPIAudit) (of request, refusal *natsserver.ApiError, err error) {
	var answer struct {
		natsserver.ApiResponse
		DeliverSubject string `json:"deliver_subject"`
	}
	if err := json.Unmarshal([]byte(event.Response), &answer); err != nil {
		return request{}, nil, fmt.Errorf("read the hub's answer %s: %w", event.ID, err)
	}
	if event.Client == nil {
		return request{}, answer.Error, nil
	}
	of = request{event.Client.User, event.Subject}
	if of.subject == "" && answer.Type == natsserver.JSApiStreamRestoreResponseType {
		chunks, _ := strings.CutPrefix(answer.DeliverSubject, "$JS.SNAPSHOT.RESTORE.")
		stream, _, _ := strings.Cut(chunks, ".")
		of.subject = streamRequest("restore", stream)
	}
	return of, answer.Error, nil
}

type lines struct {
	atLeast int
	of      func(refusal *natsserver.ApiError) bool
}

func ofAnyAnswer(*natsserver.ApiError) bool { return true }

func ofASuccess(refusal *natsserver.ApiError) bool { return refusal == nil }

func ofNoStream(refusal *natsserver.ApiError) bool {
	return refusal != nil && refusal.ErrCode == uint16(nats.JSErrCodeStreamNotFound)
}

func (r *run) expected() map[request]lines {
	expected := map[request]lines{}
	expect := func(of request, more int, answers func(*natsserver.ApiError) bool) {
		expected[of] = lines{expected[of].atLeast + more, answers}
	}
	for _, s := range r.steps.steps {
		switch asked := (request{s.Identity, streamRequest(s.Verb, s.Stream)}); {
		case s.Step == "missing":
			if strings.HasPrefix(s.Request, messageGet) {
				continue
			}
			atLeast := 0
			if s.ErrorCode == int(nats.JSErrCodeStreamNotFound) {
				atLeast = 1
			}
			expect(request{s.Identity, s.Request}, atLeast, ofNoStream)
		case s.Step != "request" || s.Verb == "snapshot":
		case s.Verb == "restore" && s.Answer == "success":
			expect(asked, 2, ofAnyAnswer)
		case s.Verb != "restore" && s.Answer != "none":
			expect(asked, 1, ofAnyAnswer)
		}
	}
	return expected
}

func (r *run) awaitLines(ctx context.Context, expected map[request]lines, readers []*instance) error {
	return r.within(ctx, 1, func(ctx context.Context) error {
		for {
			missing, err := r.missing(expected, r.observer.Events(), readers)
			if err != nil || len(missing) == 0 {
				return err
			}
			if err := sleep(ctx, 20*time.Millisecond); err != nil {
				return fmt.Errorf("within %s, not every line was written: %s: %w", r.limit, strings.Join(missing, "; "), err)
			}
		}
	})
}

func (r *run) missing(expected map[request]lines, events []natsserver.JSAPIAudit, readers []*instance) (missing []string, err error) {
	answers := map[request][]string{}
	for _, event := range events {
		of, refusal, err := requestOf(event)
		if err != nil {
			return nil, err
		}
		if lines, asked := expected[of]; asked && lines.of(refusal) {
			answers[of] = append(answers[of], event.ID)
		}
	}
	for of, lines := range expected {
		if len(answers[of]) < lines.atLeast {
			missing = append(missing, fmt.Sprintf("the observer has %d of %d answers to %s", len(answers[of]), lines.atLeast, of))
		}
	}
	for _, reader := range readers {
		read, err := os.ReadFile(filepath.Join(r.out, reader.name+".jsonl"))
		if err != nil {
			return nil, err
		}
		for of, ids := range answers {
			for _, id := range ids {
				if !strings.Contains(string(read), id) {
					missing = append(missing, fmt.Sprintf("the reader %s has no line of the answer %s to %s", reader.name, id, of))
				}
			}
		}
	}
	return missing, nil
}

func (r *run) unready(ctx context.Context, reader *instance) string {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+reader.address+"/readyz", nil)
	if err != nil {
		return err.Error()
	}
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		return err.Error()
	}
	defer func() { _ = answer.Body.Close() }()
	if answer.StatusCode == http.StatusOK {
		return ""
	}
	why, err := io.ReadAll(answer.Body)
	if err != nil {
		return err.Error()
	}
	return strings.TrimSpace(string(why))
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (r *run) on(server string, readers []*instance) []string {
	var on []string
	for _, reader := range readers {
		if slices.Contains(r.hub.ClientsOf(connectionOf(reader.name)), server) {
			on = append(on, reader.name)
		}
	}
	return on
}

func (r *run) connect(of identity, server int, options ...nats.Option) (*nats.Conn, error) {
	began, name := time.Now(), "audit-harness "+of.user
	conn, err := nats.Connect(strings.Join(r.hub.URLs(server), ","), append(options, of.as, nats.Name(name), nats.DontRandomize(),
		nats.MaxReconnects(-1), nats.ReconnectWait(100*time.Millisecond), nats.IgnoreAuthErrorAbort())...)
	if err != nil {
		return nil, fmt.Errorf("connect as %s: %w", of.user, err)
	}
	r.steps.write(step{At: began, Step: "connect", Identity: of.user, ClientName: name, ClientServer: conn.ConnectedServerName()})
	return conn, nil
}

const answerWithin = 5 * time.Second

func (r *run) ask(ctx context.Context, conn *nats.Conn, of identity, verb, stream string, body []byte) error {
	return r.send(ctx, conn, step{Step: "request", Identity: of.user, Verb: verb, Stream: stream}, streamRequest(verb, stream), body)
}

func (r *run) askLacked(ctx context.Context, conn *nats.Conn, of identity, what lack) error {
	return r.send(ctx, conn, step{Step: "missing", Identity: of.user, Request: what.request, Stream: what.stream}, what.request, what.body)
}

func (r *run) lacking(ctx context.Context, of identity, server int) error {
	if len(of.lacks) == 0 {
		return nil
	}
	conn, err := r.connect(of, server)
	if err != nil {
		return err
	}
	defer conn.Close()
	for _, each := range of.lacks {
		if err := r.askLacked(ctx, conn, of, each); err != nil {
			return err
		}
	}
	return nil
}

func (r *run) send(ctx context.Context, conn *nats.Conn, of step, subject string, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, r.limit)
	defer cancel()
	record := func(s step) {
		if s.Step == "missing" {
			s.Error = ""
		}
		r.steps.write(s)
	}
	for {
		began := of
		began.At, began.ClientServer = time.Now(), conn.ConnectedServerName()
		once, done := context.WithTimeout(ctx, answerWithin)
		msg, err := conn.RequestWithContext(once, subject, body)
		done()
		if err == nil {
			var answer struct {
				Error *nats.APIError `json:"error"`
			}
			if err := json.Unmarshal(msg.Data, &answer); err != nil {
				return fmt.Errorf("read the answer to %s: %w", subject, err)
			}
			began.Answer = "success"
			if answer.Error != nil {
				began.Answer, began.ErrorCode, began.Error = "error", int(answer.Error.ErrorCode), answer.Error.Description
			}
			record(began)
			return nil
		}
		began.Answer, began.Error = "none", err.Error()
		record(began)
		if err := sleep(ctx, 100*time.Millisecond); err != nil {
			return r.gaveUp(began, err)
		}
	}
}

func (r *run) gaveUp(last step, err error) error {
	return fmt.Errorf("the %s of %s as %s did not succeed within %s, and its last try ended with: %s: %w", cmp.Or(last.Verb, last.Request), last.Stream, last.Identity, r.limit, last.Error, err)
}

func configuration(stream string, replicas, messages int) []byte {
	return encoded(map[string]any{"name": stream, "description": marker, "storage": "file", "num_replicas": replicas, "max_msgs": messages})
}

func encoded(of map[string]any) []byte {
	body, err := json.Marshal(of)
	if err != nil {
		panic(err)
	}
	return body
}

func (r *run) writes(ctx context.Context, of identity, server int) error {
	conn, err := r.connect(of, server)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := r.ask(ctx, conn, of, "create", of.stream, configuration(of.stream, audithub.Servers, 10)); err != nil {
		return err
	}
	if err := r.ask(ctx, conn, of, "update", of.stream, configuration(of.stream, audithub.Servers, 20)); err != nil {
		return err
	}
	dispatch := of.user == r.service(config.NATSDispatch).Name()
	if dispatch {
		if err := r.askLacked(ctx, conn, of, consumerInfo(of.stream)); err != nil {
			return err
		}
	}
	var snapshot testnats.StreamSnapshot
	if err := r.transfer(ctx, conn, of, "snapshot", func(ctx context.Context) (err error) {
		snapshot, err = testnats.SnapshotStream(ctx, conn, of.stream)
		return err
	}, nil); err != nil {
		return err
	}
	remove := func(ctx context.Context) error {
		if err := r.ask(ctx, conn, of, "delete", of.stream, nil); err != nil {
			return err
		}
		return r.within(ctx, 1, func(ctx context.Context) error { return r.hub.AwaitDeleted(ctx, of.stream) })
	}
	if err := remove(ctx); err != nil {
		return err
	}
	members := []*nats.Conn{conn}
	for other := 1; other < audithub.Servers; other++ {
		member, err := r.connect(of, (server+other)%audithub.Servers)
		if err != nil {
			return err
		}
		defer member.Close()
		members = append(members, member)
	}
	var restored int
	if err := r.transfer(ctx, conn, of, "restore", func(ctx context.Context) error {
		restored = r.observer.Restored(of.stream)
		return testnats.RestoreStream(ctx, conn, of.stream, snapshot, members...)
	}, remove); err != nil {
		return err
	}
	if err := r.within(ctx, 1, func(ctx context.Context) error {
		return r.hub.AwaitRestored(ctx, r.observer, of.stream, restored)
	}); err != nil {
		return err
	}
	if dispatch {
		if err := remove(ctx); err != nil {
			return err
		}
	}
	return r.ask(ctx, conn, of, "delete", of.stream, nil)
}

func (r *run) transfer(ctx context.Context, conn *nats.Conn, of identity, verb string, whole, undo func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, r.limit)
	defer cancel()
	for {
		began := step{At: time.Now(), Step: "request", Identity: of.user, Verb: verb, Stream: of.stream, ClientServer: conn.ConnectedServerName(), Answer: "success"}
		once, cancel := context.WithTimeout(ctx, 2*answerWithin)
		err := whole(once)
		cancel()
		if err != nil {
			began.Answer, began.Error = "error", err.Error()
			var unanswered *testnats.UnansweredRequest
			var refused *nats.APIError
			switch {
			case errors.As(err, &unanswered):
				began.Answer = "none"
			case errors.As(err, &refused):
				began.ErrorCode = int(refused.ErrorCode)
			}
		}
		r.steps.write(began)
		if err == nil {
			return nil
		}
		if err := sleep(ctx, 100*time.Millisecond); err != nil {
			return r.gaveUp(began, err)
		}
		if undo == nil {
			continue
		}
		if err := undo(ctx); err != nil {
			return fmt.Errorf("%w, after the %s of %s ended with: %s", err, verb, of.stream, began.Error)
		}
	}
}

func (r *run) drill(ctx context.Context, kind config.NATSServiceKind) error {
	service, inbox := r.service(kind), natsgrant.AuditDrillInbox
	if kind == config.NATSAuditDrillControl {
		inbox = natsgrant.AuditDrillControlInbox
	}
	of := identity{user: service.Name(), as: r.hub.AsService(service)}
	conn, err := r.connect(of, 0, nats.CustomInboxPrefix(inbox))
	if err != nil {
		return err
	}
	defer conn.Close()
	return r.ask(ctx, conn, of, "delete", natsgrant.AuditDrillStream, nil)
}

func (r *run) oneServerDown(ctx context.Context, readers []*instance) error {
	reader := readers[0]
	on := r.hub.ClientsOf(connectionOf(reader.name))
	if len(on) != 1 {
		return fmt.Errorf("the reader %s is connected to %d servers", reader.name, len(on))
	}
	names := []string{audithub.Name(0), audithub.Name(1), audithub.Name(2)}
	server := slices.Index(names, on[0])
	of := identity{user: r.service(config.NATSDispatch).Name(), as: r.hub.AsService(r.service(config.NATSDispatch))}
	conn, err := r.connect(of, (server+1)%audithub.Servers)
	if err != nil {
		return err
	}
	defer conn.Close()
	r.steps.write(step{Step: "stop", Server: names[server], Instances: r.on(names[server], readers)})
	if err := r.ends("the server "+names[server], func() { r.hub.StopServers(server) }); err != nil {
		return err
	}
	if err := r.within(ctx, 1, func(ctx context.Context) error {
		if err := r.hub.AwaitReady(ctx); err != nil {
			return err
		}
		return r.observer.Ready(ctx)
	}); err != nil {
		return err
	}
	if err := r.ask(ctx, conn, of, "create", outageStream, configuration(outageStream, 1, 10)); err != nil {
		return err
	}
	if last := r.steps.steps[len(r.steps.steps)-1]; last.Answer != "success" {
		return fmt.Errorf("the create of %s as %s was refused with %d: %s", outageStream, of.user, last.ErrorCode, last.Error)
	}
	created := map[request]lines{{of.user, streamRequest("create", outageStream)}: {1, ofASuccess}}
	if err := r.awaitLines(ctx, created, readers[1:]); err != nil {
		return err
	}
	r.steps.write(step{Step: "start", Server: names[server]})
	return r.within(ctx, startLimits, func(ctx context.Context) error { return r.hub.StartServers(ctx, server) })
}

func (r *run) allServersDown(ctx context.Context, readers []*instance) error {
	var on [audithub.Servers][]string
	for i := range on {
		on[i] = r.on(audithub.Name(i), readers)
	}
	began := time.Now()
	for i := range on {
		r.steps.write(step{At: began, Step: "stop", Server: audithub.Name(i), Instances: on[i]})
	}
	if err := r.ends("the hub's servers", func() { r.hub.StopServers(0, 1, 2) }); err != nil {
		return err
	}
	if err := sleep(ctx, r.outage); err != nil {
		return err
	}
	began = time.Now()
	for i := range on {
		r.steps.write(step{At: began, Step: "start", Server: audithub.Name(i)})
	}
	return r.within(ctx, startLimits, func(ctx context.Context) error { return r.hub.StartServers(ctx, 0, 1, 2) })
}
