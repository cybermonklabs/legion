package main

import (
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

	"github.com/sjawhar/envoy/internal/auditreader"
	"github.com/sjawhar/envoy/internal/auditreader/audithub"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

type run struct {
	out           string
	services      []config.NATSService
	outage, after time.Duration
	reader        []string
	timing        auditreader.Timing

	steps *stepLog
	hub   *audithub.Hub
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

type identity struct {
	name   string
	as     nats.Option
	stream string
}

func (r *run) identity(name string, as nats.Option) identity {
	clean := strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			return c
		}
		return '_'
	}, name)
	return identity{name: name, as: as, stream: "AUDIT_HARNESS_" + clean}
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
	settings := audithub.Settings{Services: r.services, Granted: map[string]natsgrant.Permissions{}, Static: []testnats.StaticUser{audithub.Flow()}}
	for i, kind := range []config.NATSServiceKind{config.NATSWebhookListener, config.NATSDispatch, config.NATSListener} {
		service := r.service(kind)
		of := r.identity(service.Name(), func(o *nats.Options) error { return r.hub.AsService(service)(o) })
		settings.Granted[of.name] = scratchGrant(of.stream, outageStream)
		static := r.identity("static "+staticUsers[i], audithub.AsStatic(staticUsers[i]))
		grant := scratchGrant(static.stream)
		settings.Static = append(settings.Static, testnats.StaticUser{NKey: audithub.StaticPublic(staticUsers[i]), Publish: grant.Publish, Subscribe: grant.Subscribe})
		writers = append(writers, of, static)
	}
	if settings.Dir, err = os.MkdirTemp("", "audit-harness-"); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(settings.Dir)) }()
	for i := range audithub.Servers {
		r.steps.write(step{Step: "start", Server: audithub.Name(i)})
	}
	if r.hub, err = audithub.Start(ctx, settings); err != nil {
		return err
	}
	defer r.hub.Close()
	stopAsking, err := r.hub.KeepAsking()
	if err != nil {
		return err
	}
	defer stopAsking()

	var readers []*instance
	defer func() {
		for _, reader := range readers {
			err = errors.Join(err, reader.stop())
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
	if err := r.oneServerDown(ctx, readers[0]); err != nil {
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

func (i *instance) stop() error {
	i.cancel()
	var err error
	if code := <-i.exited; code != 0 {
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
	for _, reader := range readers {
		for {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+reader.address+"/readyz", nil)
			if err != nil {
				return err
			}
			answer, err := http.DefaultClient.Do(request)
			if err == nil {
				_ = answer.Body.Close()
				if answer.StatusCode == http.StatusOK {
					break
				}
			}
			if err := sleep(ctx, 100*time.Millisecond); err != nil {
				return fmt.Errorf("wait for the reader %s to be ready: %w", reader.name, err)
			}
		}
		r.steps.write(step{Step: "ready", Instances: []string{reader.name}, Server: strings.Join(r.hub.ClientsOf(connectionOf(reader.name)), ",")})
	}
	return nil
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
	began, name := time.Now(), "audit-harness "+of.name
	conn, err := nats.Connect(strings.Join(r.hub.URLs(server), ","), append(options, of.as, nats.Name(name), nats.DontRandomize(),
		nats.MaxReconnects(-1), nats.ReconnectWait(100*time.Millisecond), nats.IgnoreAuthErrorAbort())...)
	if err != nil {
		return nil, fmt.Errorf("connect as %s: %w", of.name, err)
	}
	r.steps.write(step{At: began, Step: "connect", Identity: of.name, ClientName: name, ClientServer: conn.ConnectedServerName()})
	return conn, nil
}

const answerWithin = 5 * time.Second

func (r *run) ask(ctx context.Context, conn *nats.Conn, of identity, verb, stream string, body []byte) error {
	for {
		began := step{At: time.Now(), Step: "request", Identity: of.name, Verb: verb, Stream: stream, ClientServer: conn.ConnectedServerName()}
		msg, err := conn.Request("$JS.API.STREAM."+strings.ToUpper(verb)+"."+stream, body, answerWithin)
		if err == nil {
			var answer struct {
				Error *nats.APIError `json:"error"`
			}
			if err := json.Unmarshal(msg.Data, &answer); err != nil {
				return fmt.Errorf("read the answer to the %s of %s: %w", verb, stream, err)
			}
			began.Answer = "success"
			if answer.Error != nil {
				began.Answer, began.ErrorCode, began.Error = "error", int(answer.Error.ErrorCode), answer.Error.Description
			}
			r.steps.write(began)
			return nil
		}
		began.Answer, began.Error = "none", err.Error()
		r.steps.write(began)
		if err := sleep(ctx, 100*time.Millisecond); err != nil {
			return err
		}
	}
}

func configuration(stream string, replicas, messages int) []byte {
	body, err := json.Marshal(map[string]any{"name": stream, "description": marker, "storage": "file", "num_replicas": replicas, "max_msgs": messages})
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
	var snapshot testnats.StreamSnapshot
	if err := r.transfer(ctx, conn, of, "snapshot", func(ctx context.Context) (err error) {
		snapshot, err = testnats.SnapshotStream(ctx, conn, of.stream)
		return err
	}); err != nil {
		return err
	}
	if err := r.ask(ctx, conn, of, "delete", of.stream, nil); err != nil {
		return err
	}
	if err := r.hub.AwaitDeleted(ctx, of.stream); err != nil {
		return err
	}
	if err := r.transfer(ctx, conn, of, "restore", func(ctx context.Context) error {
		return testnats.RestoreStream(ctx, conn, of.stream, snapshot)
	}); err != nil {
		return err
	}
	return r.ask(ctx, conn, of, "delete", of.stream, nil)
}

func (r *run) transfer(ctx context.Context, conn *nats.Conn, of identity, verb string, whole func(context.Context) error) error {
	for {
		began := step{At: time.Now(), Step: "request", Identity: of.name, Verb: verb, Stream: of.stream, ClientServer: conn.ConnectedServerName(), Answer: "success"}
		once, cancel := context.WithTimeout(ctx, 2*answerWithin)
		err := whole(once)
		cancel()
		if err != nil {
			began.Answer, began.Error = "error", err.Error()
		}
		r.steps.write(began)
		if err == nil {
			return nil
		}
		if err := sleep(ctx, time.Second); err != nil {
			return err
		}
	}
}

func (r *run) drill(ctx context.Context, kind config.NATSServiceKind) error {
	service, inbox := r.service(kind), natsgrant.AuditDrillInbox
	if kind == config.NATSAuditDrillControl {
		inbox = natsgrant.AuditDrillControlInbox
	}
	of := identity{name: service.Name(), as: r.hub.AsService(service)}
	conn, err := r.connect(of, 0, nats.CustomInboxPrefix(inbox))
	if err != nil {
		return err
	}
	defer conn.Close()
	return r.ask(ctx, conn, of, "delete", natsgrant.AuditDrillStream, nil)
}

func (r *run) oneServerDown(ctx context.Context, reader *instance) error {
	on := r.hub.ClientsOf(connectionOf(reader.name))
	if len(on) != 1 {
		return fmt.Errorf("the reader %s is connected to %d servers", reader.name, len(on))
	}
	names := []string{audithub.Name(0), audithub.Name(1), audithub.Name(2)}
	server := slices.Index(names, on[0])
	of := identity{name: r.service(config.NATSDispatch).Name(), as: r.hub.AsService(r.service(config.NATSDispatch))}
	conn, err := r.connect(of, (server+1)%audithub.Servers)
	if err != nil {
		return err
	}
	defer conn.Close()
	r.steps.write(step{Step: "stop", Server: names[server], Instances: []string{reader.name}})
	r.hub.StopServers(server)
	if err := r.ask(ctx, conn, of, "create", outageStream, configuration(outageStream, 1, 10)); err != nil {
		return err
	}
	r.steps.write(step{Step: "start", Server: names[server]})
	return r.hub.StartServers(ctx, server)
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
	r.hub.StopServers(0, 1, 2)
	if err := sleep(ctx, r.outage); err != nil {
		return err
	}
	began = time.Now()
	for i := range on {
		r.steps.write(step{At: began, Step: "start", Server: audithub.Name(i)})
	}
	return r.hub.StartServers(ctx, 0, 1, 2)
}
