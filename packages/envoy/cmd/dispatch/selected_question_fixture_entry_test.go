package main

import (
	"bytes"
	"context"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

func TestSelectedQuestionFixtureRejectsMalformedInputBeforeConnecting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, marker, input, refusal string
	}{
		{"empty marker", "", `{}`, "marker must be 1"},
		{"wrong marker", "true", `{}`, "marker must be 1"},
		{"malformed JSON", "1", `{`, "one bounded JSON request"},
		{"unknown field", "1", `{"serve":true}`, "one bounded JSON request"},
		{"two requests", "1", `{} {}`, "one bounded JSON request"},
		{"duplicate operation", "1", `{"operation":"reserve","operation":"restore"}`, "one bounded JSON request"},
		{"null request", "1", `null`, "operation must be reserve or restore"},
		{"missing operation", "1", `{}`, "operation must be reserve or restore"},
		{"unsupported target", "1", `{"operation":"reserve","target":{"kind":"issue"}}`, "target must name an artifact, ask or comment"},
		{"missing restoration receipt", "1", `{"operation":"restore","target":{"kind":"ask","id":"11111111-1111-4111-8111-111111111111","issue":"E2E-1"}}`, "restoration requires the matching original project-visibility receipt"},
		{"missing UUID", "1", `{"operation":"reserve","target":{"kind":"artifact","issue":"E2E-1"}}`, "target must carry a canonical UUID"},
		{"missing issue", "1", `{"operation":"reserve","target":{"kind":"ask","id":"11111111-1111-4111-8111-111111111111"}}`, "target must name its exact issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runSelectedQuestionFixtureWithEnv(tc.marker, strings.NewReader(tc.input), nil, &stdout, &stderr)
			if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.refusal) {
				t.Fatalf("exit %d, stdout %q, stderr %q; want exit 2, no result and %q", code, stdout.String(), stderr.String(), tc.refusal)
			}
		})
	}
}

func TestSelectedQuestionFixtureRefusesRedirectingEnvironment(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	input := `{"operation":"reserve","database_url":"postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-0&port=5432&sslmode=disable","database":{"host":"/tmp/dispatch-owned/worker-0","port":5432,"database":"dispatch_e2e","system_identifier":"7612345678901234567","data_directory":"/tmp/dispatch-owned/worker-0/pgdata"},"target":{"kind":"ask","id":"11111111-1111-4111-8111-111111111111","issue":"E2E-1"}}`
	for _, entry := range []string{"PGHOSTADDR=203.0.113.1", "DATABASE_URL=postgres://postgres@127.0.0.1:5432/other", "DISPATCH_E2E_IAP_FIXTURE_SERVE=1"} {
		stdout.Reset()
		stderr.Reset()
		code := runSelectedQuestionFixtureWithEnv("1", strings.NewReader(input), []string{selectedQuestionFixtureEnv + "=1", entry}, &stdout, &stderr)
		if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "no PG defaults or Dispatch serving settings") {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q; want exit 2 refusal", entry, code, stdout.String(), stderr.String())
		}
	}
}

func TestSelectedQuestionFixtureBindsEveryEffectiveDatabaseEndpoint(t *testing.T) {
	t.Parallel()
	binding := selectedQuestionFixtureDatabase{
		Host: "/tmp/dispatch-owned/worker-0", Port: 5432, Database: "dispatch_e2e",
		SystemIdentifier: "7612345678901234567", DataDirectory: "/tmp/dispatch-owned/worker-0/pgdata",
	}
	tcp := binding
	tcp.Host, tcp.Port = "127.0.0.1", 55432
	if _, err := selectedQuestionFixtureConfig("postgres://postgres@127.0.0.1:55432/dispatch_e2e?sslmode=prefer", tcp); err != nil {
		t.Fatalf("the exact declared loopback cluster was refused: %v", err)
	}
	if _, err := selectedQuestionFixtureConfig("postgres://postgres@127.0.0.1:55432/dispatch_e2e?host=localhost&sslmode=disable", tcp); err == nil {
		t.Fatal("a host override outside the exact declared endpoint was accepted")
	}
	for _, tc := range []struct {
		name, databaseURL string
		allowed           bool
	}{
		{"native socket", "postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-0&port=5432&sslmode=disable", true},
		{"other worker", "postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-1&port=5432&sslmode=disable", false},
		{"fallback host", "postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-0,203.0.113.1&port=5432&sslmode=disable", false},
		{"wrong port", "postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-0&port=5433&sslmode=disable", false},
		{"other database", "postgres://postgres@/other?host=%2Ftmp%2Fdispatch-owned%2Fworker-0&port=5432&sslmode=disable", false},
		{"dbname override", "postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-0&dbname=postgres&sslmode=disable", false},
		{"hostaddr", "postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-0&hostaddr=203.0.113.1&sslmode=disable", false},
		{"empty hostaddr", "postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-0&hostaddr=&sslmode=disable", false},
		{"empty query database", "postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-0&dbname=&sslmode=disable", false},
		{"empty query user", "postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-0&user=&sslmode=disable", false},
		{"empty query host", "postgres://postgres@/dispatch_e2e?host=&sslmode=disable", false},
		{"service override", "postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-0&service=elsewhere&sslmode=disable", false},
		{"duplicate host", "postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-0&host=%2Ftmp%2Fdispatch-owned%2Fworker-1&sslmode=disable", false},
		{"password redaction", (&url.URL{Scheme: "postgres", User: url.UserPassword("postgres", "fixture-secret"), Host: "203.0.113.1", Path: "/dispatch_e2e", RawQuery: "sslmode=disable"}).String(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := selectedQuestionFixtureConfig(tc.databaseURL, binding)
			if (err == nil) != tc.allowed {
				t.Fatalf("config allowed = %t, want %t; error %v", err == nil, tc.allowed, err)
			}
			if err != nil && strings.Contains(err.Error(), "fixture-secret") {
				t.Fatal("the refusal printed the database password")
			}
		})
	}
	config, err := store.ConnConfig("postgres://postgres@/dispatch_e2e?host=%2Ftmp%2Fdispatch-owned%2Fworker-0&port=5432&sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	config.Fallbacks = append(config.Fallbacks, &pgconn.FallbackConfig{Host: "203.0.113.1", Port: 5432})
	if err := selectedQuestionFixtureEndpoints(config, binding); err == nil {
		t.Fatal("an effective fallback outside the declared worker endpoint was accepted")
	}
}

func TestSelectedQuestionFixtureRestorationBindsTheStoredAuthorAndOriginalNode(t *testing.T) {
	t.Parallel()
	target := selectedQuestionFixtureTarget{Kind: "artifact", ID: "11111111-1111-4111-8111-111111111111", Issue: "E2E-1"}
	node := graphstore.Node{
		Kind: "artifact", ID: "E2E-1/notes.md", Supertag: "document", Project: "E2E",
		Visibility: graphstore.VisibilityProject, MadeBy: model.Actor{Kind: "user", ID: "alice"},
		MadeAt: time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC),
	}
	receipt := selectedQuestionFixtureReceiptOf(target, node)
	node.Visibility = graphstore.VisibilityAuthor
	if err := selectedQuestionFixtureRestoration(target, node, receipt); err != nil {
		t.Fatalf("the original node could not be restored: %v", err)
	}
	for _, change := range []struct {
		name string
		edit func(*graphstore.Node, *selectedQuestionFixtureReceipt)
	}{
		{"different graph address", func(n *graphstore.Node, _ *selectedQuestionFixtureReceipt) { n.ID = "E2E-1/other.md" }},
		{"different issue", func(_ *graphstore.Node, r *selectedQuestionFixtureReceipt) { r.Target.Issue = "E2E-2" }},
		{"different project", func(n *graphstore.Node, _ *selectedQuestionFixtureReceipt) { n.Project = "OTHER" }},
		{"different author", func(n *graphstore.Node, _ *selectedQuestionFixtureReceipt) { n.MadeBy.ID = "bob" }},
		{"body-named session", func(n *graphstore.Node, _ *selectedQuestionFixtureReceipt) {
			n.MadeBy = model.Actor{Kind: "session", ID: "alice"}
		}},
		{"changed creation", func(n *graphstore.Node, _ *selectedQuestionFixtureReceipt) { n.MadeAt = n.MadeAt.Add(time.Second) }},
		{"changed source event", func(n *graphstore.Node, _ *selectedQuestionFixtureReceipt) { n.SourceEvent++ }},
		{"inferred prior visibility", func(_ *graphstore.Node, r *selectedQuestionFixtureReceipt) {
			r.Visibility = graphstore.VisibilityAuthor
		}},
		{"not reserved", func(n *graphstore.Node, _ *selectedQuestionFixtureReceipt) {
			n.Visibility = graphstore.VisibilityProject
		}},
	} {
		t.Run(change.name, func(t *testing.T) {
			changed, prior := node, receipt
			change.edit(&changed, &prior)
			if err := selectedQuestionFixtureRestoration(target, changed, prior); err == nil {
				t.Fatal("a mismatched restoration was accepted")
			}
		})
	}
}

func TestSelectedQuestionFixturePreservesTheOriginalNodeAcrossReservation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	textversionstest.SeedProject(t, database)
	var target selectedQuestionFixtureTarget
	var graphID string
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		issue := textversionstest.InsertIssue(t, tx, 1, "Selected question fixture")
		target.Kind, target.Issue = graphstore.KindArtifact, issue.Key
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, $2, 'selected-notes', 'selected-notes.md', 'doc', '{"kind":"user","id":"alice"}')
			returning id::text, ref_key
		`, issue.Key, textversionstest.Project).Scan(&target.ID, &graphID); err != nil {
			t.Fatalf("create the selected document: %v", err)
		}
		who := model.Actor{Kind: "user", ID: "alice"}
		event, err := events.NewBroker().Append(ctx, tx, model.Event{
			IssueKey: &issue.Key, Type: "artifact.created", Actor: who,
			Payload: map[string]any{"artifact_id": target.ID},
		})
		if err != nil {
			t.Fatalf("append the document's actual creation event: %v", err)
		}
		var at time.Time
		if err := tx.QueryRow(ctx, `select now()`).Scan(&at); err != nil {
			t.Fatalf("read the document's creation time: %v", err)
		}
		node := graphstore.ArtifactNode(graphID, textversionstest.Project, "", who, at)
		node.SourceEvent = event.ID
		if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, nil); err != nil {
			t.Fatalf("write the caused document node: %v", err)
		}
	})
	read := func() graphstore.Node {
		t.Helper()
		node, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, target.Kind, graphID)
		if err != nil || !found {
			t.Fatalf("read the fixture target: found=%t error=%v", found, err)
		}
		return node
	}
	original := read()
	if original.SourceEvent <= graphstore.NoEvent {
		t.Fatalf("the created document has source event %d, want its nonzero creation event", original.SourceEvent)
	}
	config := database.Pool.Config().ConnConfig
	binding := selectedQuestionFixtureDatabase{
		Host: config.Host, Port: config.Port, Database: config.Database,
	}
	var serverPort uint16
	if err := database.Pool.QueryRow(ctx, `
		select system_identifier::text, current_setting('data_directory'), current_setting('port')::int
		from pg_control_system()
	`).Scan(&binding.SystemIdentifier, &binding.DataDirectory, &serverPort); err != nil {
		t.Fatalf("read the isolated cluster's identity: %v", err)
	}
	if serverPort != binding.Port {
		t.Fatalf("the fixture connects to port %d but the isolated server names %d", binding.Port, serverPort)
	}
	invoke := func(operation string, prior *selectedQuestionFixtureReceipt) selectedQuestionFixtureReceipt {
		t.Helper()
		raw, err := json.Marshal(selectedQuestionFixtureRequest{
			Operation: operation, DatabaseURL: config.ConnString(), Database: binding,
			Target: target, Prior: prior,
		})
		if err != nil {
			t.Fatalf("encode the fixture request: %v", err)
		}
		var stdout, stderr bytes.Buffer
		if code := runSelectedQuestionFixtureWithEnv("1", bytes.NewReader(raw), nil, &stdout, &stderr); code != 0 {
			t.Fatalf("%s the caused target: exit %d, stderr %s", operation, code, stderr.String())
		}
		var result selectedQuestionFixtureResult
		if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
			t.Fatalf("decode the fixture result: %v", err)
		}
		if result.Protocol != selectedQuestionFixtureProtocol || result.Operation != operation {
			t.Fatalf("unexpected fixture result: %+v", result)
		}
		return result.Prior
	}
	receipt := invoke("reserve", nil)
	reserved := original
	reserved.Visibility = graphstore.VisibilityAuthor
	if got := read(); !reflect.DeepEqual(got, reserved) {
		t.Fatalf("reservation changed more than visibility: got %+v, want %+v", got, reserved)
	}
	invoke("restore", &receipt)
	if got := read(); !reflect.DeepEqual(got, original) {
		t.Fatalf("restoration changed the original document node: got %+v, want %+v", got, original)
	}
	history, err := graphstore.History(ctx, database.Pool, target.Kind, graphID, graphstore.AttributeVisibility)
	if err != nil {
		t.Fatalf("read the fixture's visibility history: %v", err)
	}
	if len(history) != 3 {
		t.Fatalf("the round trip wrote %d visibility tuples, want the original, reservation and restoration", len(history))
	}
	for index, visibility := range []string{graphstore.VisibilityProject, graphstore.VisibilityAuthor, graphstore.VisibilityProject} {
		cause := graphstore.NoEvent
		if index == 0 {
			cause = original.SourceEvent
		}
		if tuple := history[index]; tuple.ToID != visibility || tuple.SourceEvent != cause {
			t.Errorf("visibility transition %d: value %q, cause %d; want %q, cause %d",
				index, tuple.ToID, tuple.SourceEvent, visibility, cause)
		}
	}
}

const selectedQuestionFixtureEnv = "DISPATCH_E2E_SELECTED_QUESTION_FIXTURE"

const selectedQuestionFixtureProtocol = "dispatch-selected-question-reservation/v1"

type selectedQuestionFixtureTarget struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Issue string `json:"issue"`
}

type selectedQuestionFixtureDatabase struct {
	Host             string `json:"host"`
	Port             uint16 `json:"port"`
	Database         string `json:"database"`
	SystemIdentifier string `json:"system_identifier"`
	DataDirectory    string `json:"data_directory"`
}

type selectedQuestionFixtureReceipt struct {
	Target      selectedQuestionFixtureTarget `json:"target"`
	GraphID     string                        `json:"graph_id"`
	Project     string                        `json:"project"`
	Author      model.Actor                   `json:"author"`
	MadeAt      time.Time                     `json:"made_at"`
	SourceEvent string                        `json:"source_event"`
	Visibility  string                        `json:"visibility"`
}

type selectedQuestionFixtureRequest struct {
	Operation   string                          `json:"operation"`
	DatabaseURL string                          `json:"database_url"`
	Database    selectedQuestionFixtureDatabase `json:"database"`
	Target      selectedQuestionFixtureTarget   `json:"target"`
	Prior       *selectedQuestionFixtureReceipt `json:"prior,omitempty"`
}

type selectedQuestionFixtureResult struct {
	Protocol  string                         `json:"protocol"`
	Operation string                         `json:"operation"`
	Prior     selectedQuestionFixtureReceipt `json:"prior"`
}

func runSelectedQuestionFixture(marker string, input io.Reader, stdout, stderr io.Writer) int {
	return runSelectedQuestionFixtureWithEnv(marker, input, os.Environ(), stdout, stderr)
}

func runSelectedQuestionFixtureWithEnv(marker string, input io.Reader, environ []string, stdout, stderr io.Writer) int {
	refuse := func(message string) int {
		fmt.Fprintln(stderr, "selected-question fixture: "+message)
		return 2
	}
	if marker != "1" {
		return refuse("marker must be 1")
	}
	raw, err := io.ReadAll(io.LimitReader(input, 32769))
	if err != nil || len(raw) > 32768 {
		return refuse("input must be one bounded JSON request")
	}
	var request selectedQuestionFixtureRequest
	if err := json.Unmarshal(raw, &request, json.RejectUnknownMembers(true)); err != nil {
		return refuse("input must be one bounded JSON request")
	}
	if err := selectedQuestionFixtureInput(request); err != nil {
		return refuse(err.Error())
	}
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "PG") || name == "DATABASE_URL" ||
			strings.HasPrefix(name, "ENVOY_") || strings.HasPrefix(name, "NATS_") ||
			(strings.HasPrefix(name, "DISPATCH_") && name != selectedQuestionFixtureEnv) {
			return refuse("child environment must contain no PG defaults or Dispatch serving settings")
		}
	}
	config, err := selectedQuestionFixtureConfig(request.DatabaseURL, request.Database)
	if err != nil {
		return refuse(err.Error())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		fmt.Fprintln(stderr, "selected-question fixture: could not connect to the declared worker database")
		return 1
	}
	defer conn.Close(ctx)
	var result []byte
	var operationErr error
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) (err error) {
		defer func() { operationErr = err }()
		var database, systemIdentifier, dataDirectory string
		var port uint16
		if err := tx.QueryRow(ctx, `
			select current_database(), system_identifier::text,
			       current_setting('data_directory'), current_setting('port')::int
			from pg_control_system()
		`).Scan(&database, &systemIdentifier, &dataDirectory, &port); err != nil {
			return errors.New("could not read the worker cluster identity")
		}
		declared := request.Database
		if database != declared.Database || systemIdentifier != declared.SystemIdentifier ||
			dataDirectory != declared.DataDirectory || port != declared.Port {
			return errors.New("the connected database does not match the harness-owned cluster")
		}
		graphID, project, err := selectedQuestionFixtureOwner(ctx, tx, request.Target)
		if err != nil {
			return err
		}
		node, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, request.Target.Kind, graphID)
		if err != nil {
			return errors.New("could not read the existing selected graph node")
		}
		if !found {
			return errors.New("the selected target has no existing graph node")
		}
		if err := selectedQuestionFixtureNode(request.Target, node, project); err != nil {
			return err
		}
		var prior selectedQuestionFixtureReceipt
		if request.Operation == "reserve" {
			if node.Visibility != graphstore.VisibilityProject {
				return errors.New("reservation requires the original project visibility")
			}
			prior = selectedQuestionFixtureReceiptOf(request.Target, node)
			node.Visibility, err = graphstore.VisibilityFor(graphstore.VisibilityAuthor, node.MadeBy)
			if err != nil {
				return errors.New("the stored author cannot reserve the selected target")
			}
			node.SourceEvent = graphstore.NoEvent
			if err := graphseedtest.SeedAuthorOnly(ctx, tx, node); err != nil {
				return errors.New("could not reserve the existing selected target")
			}
		} else {
			prior = *request.Prior
			if err := selectedQuestionFixtureRestoration(request.Target, node, prior); err != nil {
				return err
			}
			node.Visibility = prior.Visibility
			node.SourceEvent = graphstore.NoEvent
			node.KeepsCause = true
			if err := graphstore.Write(ctx, tx, []graphstore.Node{node}, nil); err != nil {
				return errors.New("could not restore the existing selected target")
			}
		}
		result, err = json.Marshal(selectedQuestionFixtureResult{
			Protocol: selectedQuestionFixtureProtocol, Operation: request.Operation, Prior: prior,
		})
		if err != nil || len(result) > 16384 {
			return errors.New("the fixture result exceeds its bounded non-secret protocol")
		}
		return nil
	}); err != nil {
		if operationErr != nil {
			fmt.Fprintf(stderr, "selected-question fixture: %v\n", operationErr)
		} else {
			fmt.Fprintln(stderr, "selected-question fixture: the transaction could not commit")
		}
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "%s\n", result); err != nil {
		return 1
	}
	return 0
}

var (
	selectedQuestionFixtureIssue            = regexp.MustCompile(`^[A-Z][A-Z0-9_-]*-[1-9][0-9]*$`)
	selectedQuestionFixtureSystemIdentifier = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)
)

func selectedQuestionFixtureInput(request selectedQuestionFixtureRequest) error {
	if request.Operation != "reserve" && request.Operation != "restore" {
		return errors.New("operation must be reserve or restore")
	}
	switch request.Target.Kind {
	case graphstore.KindArtifact, graphstore.KindAsk, graphstore.KindComment:
	default:
		return errors.New("target must name an artifact, ask or comment")
	}
	id, err := uuid.Parse(request.Target.ID)
	if err != nil || id == uuid.Nil || id.String() != request.Target.ID {
		return errors.New("target must carry a canonical UUID")
	}
	if len(request.Target.Issue) > 128 || !selectedQuestionFixtureIssue.MatchString(request.Target.Issue) {
		return errors.New("target must name its exact issue")
	}
	if request.Operation == "reserve" && request.Prior != nil {
		return errors.New("reservation must not supply a restoration receipt")
	}
	if request.Operation == "restore" && (request.Prior == nil ||
		request.Prior.Target != request.Target || request.Prior.Visibility != graphstore.VisibilityProject) {
		return errors.New("restoration requires the matching original project-visibility receipt")
	}
	return nil
}

func selectedQuestionFixtureConfig(raw string, binding selectedQuestionFixtureDatabase) (*pgx.ConnConfig, error) {
	refused := errors.New("database URL must name only the exact harness-owned worker endpoint and database")
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") ||
		parsed.Fragment != "" || parsed.Opaque != "" {
		return nil, refused
	}
	params, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return nil, refused
	}
	for key, values := range params {
		switch key {
		case "host", "port", "dbname", "user", "password", "sslmode", "connect_timeout", "application_name":
		default:
			return nil, refused
		}
		if len(values) != 1 {
			return nil, refused
		}
		if (key == "host" || key == "port" || key == "dbname" || key == "user") && values[0] == "" {
			return nil, refused
		}
	}
	if parsed.Path == "" || parsed.Path == "/" {
		if params.Get("dbname") == "" {
			return nil, refused
		}
	}
	if (parsed.User == nil || parsed.User.Username() == "") && params.Get("user") == "" {
		return nil, refused
	}
	if binding.Host == "" || binding.Port == 0 || binding.Database == "" ||
		binding.Database == "postgres" || binding.Database == "template0" || binding.Database == "template1" ||
		!selectedQuestionFixtureSystemIdentifier.MatchString(binding.SystemIdentifier) ||
		!filepath.IsAbs(binding.DataDirectory) || filepath.Clean(binding.DataDirectory) != binding.DataDirectory {
		return nil, refused
	}
	if filepath.IsAbs(binding.Host) {
		if filepath.Clean(binding.Host) != binding.Host || strings.Contains(binding.Host, ",") {
			return nil, refused
		}
	} else if ip := net.ParseIP(binding.Host); binding.Host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return nil, refused
	}
	config, err := store.ConnConfig(raw)
	if err != nil {
		return nil, refused
	}
	if err := selectedQuestionFixtureEndpoints(config, binding); err != nil {
		return nil, err
	}
	return config, nil
}

func selectedQuestionFixtureEndpoints(config *pgx.ConnConfig, binding selectedQuestionFixtureDatabase) error {
	refused := errors.New("effective database hosts, ports and database must match the declared worker")
	if config.Host != binding.Host || config.Port != binding.Port || config.Database != binding.Database {
		return refused
	}
	for _, fallback := range config.Fallbacks {
		if fallback.Host != binding.Host || fallback.Port != binding.Port {
			return refused
		}
	}
	return nil
}

func selectedQuestionFixtureOwner(ctx context.Context, tx pgx.Tx, target selectedQuestionFixtureTarget) (string, string, error) {
	var graphID, project string
	switch target.Kind {
	case graphstore.KindArtifact:
		if err := tx.QueryRow(ctx, `
			select a.ref_key, i.project_key
			from artifacts a join issues i on i.key = a.issue_key
			where a.id = $1::uuid and a.issue_key = $2 and a.kind = 'doc'
		`, target.ID, target.Issue).Scan(&graphID, &project); err != nil {
			return "", "", errors.New("the document UUID does not name a document of the exact fixture issue")
		}
	case graphstore.KindAsk:
		if err := tx.QueryRow(ctx, `
			select a.id::text, i.project_key
			from asks a join issues i on i.key = a.issue_key
			where a.id = $1::uuid and a.issue_key = $2
		`, target.ID, target.Issue).Scan(&graphID, &project); err != nil {
			return "", "", errors.New("the ask UUID does not belong to the exact fixture issue")
		}
	case graphstore.KindComment:
		if err := tx.QueryRow(ctx, `
			select c.id::text, i.project_key
			from comments c join issues i on i.key = c.issue_key
			where c.id = $1::uuid and c.issue_key = $2
		`, target.ID, target.Issue).Scan(&graphID, &project); err != nil {
			return "", "", errors.New("the comment UUID does not belong to the exact fixture issue")
		}
	}
	if graphID == "" || project == "" {
		return "", "", errors.New("the fixture target must have an existing graph address and owning project")
	}
	return graphID, project, nil
}

func selectedQuestionFixtureNode(target selectedQuestionFixtureTarget, node graphstore.Node, project string) error {
	supertag := target.Kind
	if target.Kind == graphstore.KindArtifact {
		supertag = graphstore.SupertagDocument
	}
	if node.Kind != target.Kind || node.Supertag != supertag || node.Project != project ||
		len(node.Parties) != 0 || node.Restates {
		return errors.New("the selected graph node does not match its fixture kind and project")
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	if node.MadeBy.Kind != alice.Kind || node.MadeBy.ID != alice.ID ||
		!graphstore.ProvesAuthor(node.MadeBy) || !graphstore.SameAuthor(node.MadeBy, alice) {
		return errors.New("the selected graph node was not authored by the proven user alice")
	}
	return nil
}

func selectedQuestionFixtureReceiptOf(target selectedQuestionFixtureTarget, node graphstore.Node) selectedQuestionFixtureReceipt {
	return selectedQuestionFixtureReceipt{
		Target: target, GraphID: node.ID, Project: node.Project,
		Author: node.MadeBy.Recorded(), MadeAt: node.MadeAt, SourceEvent: strconv.FormatInt(node.SourceEvent, 10), Visibility: node.Visibility,
	}
}

func selectedQuestionFixtureRestoration(target selectedQuestionFixtureTarget, node graphstore.Node, prior selectedQuestionFixtureReceipt) error {
	if prior.Target != target || prior.GraphID != node.ID || prior.Project != node.Project ||
		!reflect.DeepEqual(prior.Author, node.MadeBy.Recorded()) || !prior.MadeAt.Equal(node.MadeAt) ||
		prior.SourceEvent != strconv.FormatInt(node.SourceEvent, 10) ||
		prior.Visibility != graphstore.VisibilityProject || node.Visibility != graphstore.VisibilityAuthor {
		return errors.New("restoration does not match the original target, author, creation, source event and project visibility")
	}
	return selectedQuestionFixtureNode(target, node, prior.Project)
}
