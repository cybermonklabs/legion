//go:build unix

package natscallout

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
)

func TestOnlyDispatchsUserMayUseTheRoomSubjects(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	sharedSeed, sharedKey := testnats.User(t)
	hostSeed, hostKey := testnats.User(t)
	shared, host := natsgrant.SessionPattern(), natsgrant.Host("example-host-a")
	url := testnats.StartWithCallout(t, keys,
		testnats.StaticUser{NKey: sharedKey, Publish: shared.Publish, Subscribe: shared.Subscribe},
		testnats.StaticUser{NKey: hostKey, Publish: host.Publish, Subscribe: host.Subscribe},
	)
	session := newSession(t, "ses_a", 15*time.Minute)
	now := time.Now()
	startService(t, url, keys, Deps{
		Introspect: introspector(session),
		ServiceToken: serviceTokens(map[string]platformToken{
			"dispatch-token":         {account: "system:serviceaccount:dispatch:dispatch", issued: now, expiry: now.Add(time.Hour)},
			"listener-token":         {account: listenerAccount, issued: now, expiry: now.Add(time.Hour)},
			"webhook-listener-token": {account: webhookListenerAccount, issued: now, expiry: now.Add(time.Hour)},
		}),
	}, Decide)

	collectErrors := func(errs chan<- error) nats.ErrHandler {
		return func(_ *nats.Conn, _ *nats.Subscription, err error) { errs <- err }
	}
	connectService := func(t *testing.T, token string, errs chan<- error) *nats.Conn {
		t.Helper()
		nc, err := connectWithServiceToken(t, url, token)
		require.NoError(t, err)
		nc.SetErrorHandler(collectErrors(errs))
		return nc
	}
	connectStatic := func(t *testing.T, seed string, errs chan<- error) *nats.Conn {
		t.Helper()
		nc, err := testnats.ConnectSeed(t, url, seed, nats.ErrorHandler(collectErrors(errs)))
		require.NoError(t, err)
		t.Cleanup(nc.Close)
		return nc
	}
	flush := func(t *testing.T, nc *nats.Conn) {
		t.Helper()
		require.NoError(t, nc.FlushWithContext(testnats.Context(t)))
	}
	flushDispatch := func(t *testing.T, nc *nats.Conn, errs <-chan error) {
		t.Helper()
		flush(t, nc)
		// The client reads a permission error before the flush's PONG, but runs its handler asynchronously.
		if nc.LastError() != nil {
			t.Fatalf("Dispatch received an asynchronous error: %v", testwait.Receive(t, "Dispatch's connection error", errs))
		}
	}
	next := func(t *testing.T, sub *nats.Subscription) *nats.Msg {
		t.Helper()
		msg, err := sub.NextMsgWithContext(testwait.Context(t))
		require.NoError(t, err, "receive on %q", sub.Subject)
		return msg
	}

	aErrs, bErrs := make(chan error, 16), make(chan error, 16)
	a := connectService(t, "dispatch-token", aErrs)
	b := connectService(t, "dispatch-token", bErrs)
	if !t.Run("Dispatch", func(t *testing.T) {
		rooms, err := a.SubscribeSync("dispatch.rooms.>")
		require.NoError(t, err)
		flushDispatch(t, a, aErrs)

		relay := []byte{0, 1, 2, 255}
		require.NoError(t, b.Publish("dispatch.rooms.doc-1.relay", relay))
		flushDispatch(t, b, bErrs)
		msg := next(t, rooms)
		require.Equal(t, "dispatch.rooms.doc-1.relay", msg.Subject)
		require.Equal(t, relay, msg.Data)

		replies, err := b.SubscribeSync("dispatch.rooms.doc-1.query.r1")
		require.NoError(t, err)
		require.NoError(t, b.PublishRequest("dispatch.rooms.doc-1.query", "dispatch.rooms.doc-1.query.r1", []byte("query")))
		flushDispatch(t, b, bErrs)
		request := next(t, rooms)
		require.Equal(t, "dispatch.rooms.doc-1.query", request.Subject)
		require.Equal(t, "dispatch.rooms.doc-1.query.r1", request.Reply)
		require.Equal(t, []byte("query"), request.Data)
		require.NoError(t, a.Publish(request.Reply, []byte("answer")))
		flushDispatch(t, a, aErrs)
		answer := next(t, replies)
		require.Equal(t, "dispatch.rooms.doc-1.query.r1", answer.Subject)
		require.Equal(t, []byte("answer"), answer.Data)
	}) {
		return
	}

	t.Run("other users", func(t *testing.T) {
		rooms, err := b.SubscribeSync("dispatch.rooms.>")
		require.NoError(t, err)
		flushDispatch(t, b, bErrs)
		for _, row := range []struct {
			name    string
			connect func(*testing.T, chan<- error) *nats.Conn
		}{
			{"admitted session", func(t *testing.T, errs chan<- error) *nats.Conn {
				nc, err := connectSession(t, url, session, errs)
				require.NoError(t, err)
				return nc
			}},
			{"shared session", func(t *testing.T, errs chan<- error) *nats.Conn {
				return connectStatic(t, sharedSeed, errs)
			}},
			{"listener", func(t *testing.T, errs chan<- error) *nats.Conn {
				return connectService(t, "listener-token", errs)
			}},
			{"webhook listener", func(t *testing.T, errs chan<- error) *nats.Conn {
				return connectService(t, "webhook-listener-token", errs)
			}},
			{"host", func(t *testing.T, errs chan<- error) *nats.Conn {
				return connectStatic(t, hostSeed, errs)
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				errs := make(chan error, 16)
				nc := row.connect(t, errs)
				requireViolation := func(want string) {
					t.Helper()
					flush(t, nc)
					// Fail promptly if the PONG arrived without the expected refusal, then read the callback.
					require.ErrorContains(t, nc.LastError(), want)
					require.ErrorContains(t, testwait.Receive(t, want, errs), want)
				}
				require.NoError(t, nc.Publish("dispatch.rooms.doc-1.relay", []byte(row.name)))
				requireViolation(`Permissions Violation for Publish to "dispatch.rooms.doc-1.relay"`)
				_, err := nc.SubscribeSync("dispatch.rooms.>")
				require.NoError(t, err)
				requireViolation(`Permissions Violation for Subscription to "dispatch.rooms.>"`)

				// The server processed the refused publish before the flush returned. If it
				// delivered the message anyway, the Dispatch subscriber sees it before this marker.
				require.NoError(t, a.Publish("dispatch.rooms.doc-1.relay", []byte("marker")))
				flushDispatch(t, a, aErrs)
				msg := next(t, rooms)
				require.Equal(t, "dispatch.rooms.doc-1.relay", msg.Subject)
				require.Equal(t, []byte("marker"), msg.Data, "%s's refused publish reached Dispatch", row.name)
			})
		}
	})
}

func TestOnlyTheDispatchServiceGetsTheRoomSubjects(t *testing.T) {
	t.Parallel()
	kinds := declaredValues[config.NATSServiceKind](t, kindConversion)
	phases := declaredValues[natsgrant.OperatorPhase](t, noConversion)
	want := map[config.NATSServiceKind]bool{
		config.NATSDispatch:          true,
		config.NATSListener:          false,
		config.NATSWebhookListener:   false,
		config.NATSIntakeReceiver:    false,
		config.NATSDaemon:            false,
		config.NATSMeasure:           false,
		config.NATSJSRead:            false,
		config.NATSProofFrontier:     false,
		config.NATSStepDown:          false,
		config.NATSOSSVFind:          false,
		config.NATSOSSVFindConsumers: false,
		config.NATSTopology:          false,
		config.NATSConsumerAge:       false,
		config.NATSConsumerDrill:     false,
		config.NATSOwner:             false,
		config.NATSCaptureRead:       false,
		config.NATSOperator:          false,
		config.NATSProbe:             false,
		config.NATSEdgeListener:      false,
	}
	reaches := func(entry string) bool {
		fields := strings.Fields(entry)
		return len(fields) > 0 && natsserver.SubjectsCollide(fields[0], "dispatch.rooms.>")
	}
	check := func(t *testing.T, grant natsgrant.Permissions, allowed bool) {
		t.Helper()
		require.Equal(t, allowed, slices.ContainsFunc(grant.Publish, reaches), "publish reach of dispatch.rooms.>")
		require.Equal(t, allowed, slices.ContainsFunc(grant.Subscribe, reaches), "subscribe reach of dispatch.rooms.>")
	}
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			allowed, known := want[kind]
			require.True(t, known, "no room-subject expectation for kind %q", kind)
			grants := admittedServiceGrants(t, kind, phases)
			if allowed {
				require.NotEmpty(t, grants, "%s has no admitted grant", kind)
			}
			for _, grant := range grants {
				check(t, grant, allowed)
			}
		})
	}
	t.Run("session", func(t *testing.T) {
		grant, err := natsgrant.Session("ses_a")
		require.NoError(t, err)
		check(t, grant, false)
	})
}

// kindConversion is the one place config makes a NATSServiceKind from a string at run time: the
// parser's reading of an entry's first field, which its switch then holds to the constants.
const kindConversion = "parseNATSService: NATSServiceKind(parts[0])"

// noConversion says a package makes no value of a type from a string at run time. natsgrant makes
// no OperatorPhase so: the hold row's reader makes one (HoldView.verified), and its switch holds it
// to natsgrant's constants.
const noConversion = ""

// declaredValues is every value of T, a named string type, that the source of T's package holds as
// a constant, in any of its files and in any spelling: a typed constant, a conversion of a literal,
// or an untyped constant a switch case or a composite literal gives the type. It type-checks the
// package from its source and its imports from their export data, so a value added there is read
// here with no list of this test's own. A T made from a string at run time anywhere in the package
// but conversion fails the test, since the value it holds cannot be read.
func declaredValues[T ~string](t *testing.T, conversion string) []T {
	t.Helper()
	named := reflect.TypeFor[T]()
	path, typeName := named.PkgPath(), named.Name()
	module, err := filepath.Abs(testcheckout.In(t, "../../.."))
	require.NoError(t, err)
	list := exec.Command("go", "list", "-deps", "-export", "-json=ImportPath,Dir,GoFiles,Export", path)
	list.Dir = module
	output, err := testgo.Output(list)
	require.NoError(t, err, "go list %s's packages", path)
	type listedPackage struct {
		ImportPath, Dir, Export string
		GoFiles                 []string
	}
	listed := map[string]listedPackage{}
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg listedPackage
		err := decoder.Decode(&pkg)
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		listed[pkg.ImportPath] = pkg
	}
	source, ok := listed[path]
	require.True(t, ok, "go list named no %s", path)

	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range source.GoFiles {
		file, err := parser.ParseFile(fset, filepath.Join(source.Dir, name), nil, 0)
		require.NoError(t, err)
		files = append(files, file)
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
	check := types.Config{Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		pkg, ok := listed[path]
		if !ok || pkg.Export == "" {
			return nil, fmt.Errorf("no export data for %s", path)
		}
		return os.Open(pkg.Export)
	})}
	checked, err := check.Check(path, fset, files, info)
	require.NoError(t, err)
	typeObject := checked.Scope().Lookup(typeName)
	require.NotNil(t, typeObject, "%s declares no %s", path, typeName)
	valueType := typeObject.Type()

	seen := map[T]bool{}
	for expr, value := range info.Types {
		if value.Value == nil || !types.Identical(value.Type, valueType) {
			continue
		}
		require.Equal(t, constant.String, value.Value.Kind(), "a constant of %s's type %s is no string: %s", path, typeName, types.ExprString(expr))
		seen[T(constant.StringVal(value.Value))] = true
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok || len(call.Args) != 1 || !info.Types[call.Fun].IsType() || !types.Identical(info.Types[call.Fun].Type, valueType) || info.Types[call.Args[0]].Value != nil {
					return true
				}
				site := "a declaration outside any function: " + types.ExprString(call)
				if function, ok := decl.(*ast.FuncDecl); ok {
					site = function.Name.Name + ": " + types.ExprString(call)
				}
				require.Equal(t, conversion, site, "%s makes a value of its type %s from a string at run time at %s, so the values it holds cannot be read from its source", path, typeName, fset.Position(call.Pos()))
				return true
			})
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// reviewedProject is the project the reviewed supported operations (natslayout/reviewed) name in a
// proof-frontier durable, the project admittedServiceGrants builds that kind's grant for.
const reviewedProject = "PROJ"

// admittedServiceGrants applies scopeGrant and guard, in the configured account, to the service's
// broadest grant for each kind, and each grant of the operator's hold phases as a server with no
// step tag has it answered (noTagOperatorGrant).
func admittedServiceGrants(t testing.TB, kind config.NATSServiceKind, phases []natsgrant.OperatorPhase) []natsgrant.Permissions {
	t.Helper()
	entry := config.NATSService{Kind: kind, MachineID: "example-machine", AllProjects: true}
	if kind == config.NATSEdgeListener {
		entry.AllProjects, entry.Projects = false, []string{"PRIV"}
	} else if kind == config.NATSProofFrontier {
		entry.MachineID, entry.AllProjects, entry.Projects = "", false, []string{reviewedProject}
	}
	var admitted []natsgrant.Permissions
	admit := func(entry config.NATSService, grant natsgrant.Permissions) {
		if scoped, err := scopeGrant(entry, grant); err == nil && guard(config.GlobalNATSAccount, Decision{Grant: scoped}) == nil {
			admitted = append(admitted, scoped)
		}
	}
	if kind == config.NATSOperator {
		for _, phase := range phases {
			admit(entry, noTagOperatorGrant(t, phase))
		}
		return admitted
	}
	admit(entry, serviceGrant(entry))
	return admitted
}
