package intake

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/natsgrant"

	"github.com/sjawhar/legion/daemon/internal/testnats"
)

var daemonDurableNames = []struct {
	name   string
	atBoot bool
}{
	{"legion-go-CAPTURE-dispatch", true},
	{"legion-go-CAPTURE-github", false},
	{"legion-go-CAPTURE-kept", true},
	{"legion-go-CAPTURE-wake", true},
	{"legion-go-CAPTURE-wake-project", true}, // the public reader; every start with a wake trust record also opens its %2 (privateWakeReader)
	{"legion-go-capture-answers", false},
}

// privateWakeReader reads the project's private wake subject: the fixed alternate %2 of the project
// wake name (projectWakeName), which the listener may not delete either.
const privateWakeReader = "legion-go-CAPTURE-wake-project%2"

func TestEachDaemonDurableNameIsInItsFamilyAndProtectedFromTheListener(t *testing.T) {
	pc, err := natsgrant.NewProtectedConsumers([]string{"CAPTURE"}, []string{"m"})
	if err != nil {
		t.Fatal(err)
	}
	family := consumernames.DaemonDurables("CAPTURE")
	deny := pc.Deny(natsgrant.Listener("m"), natsgrant.SessionListenerOwner("m")).PublishDeny
	for _, row := range daemonDurableNames {
		if !slices.Contains(family, row.name) {
			t.Errorf("daemon durable %s absent from its family: %v", row.name, family)
		}
		for _, fixed := range []string{row.name, row.name + "%2"} {
			if subject := "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS." + fixed; !slices.Contains(deny, subject) {
				t.Errorf("listener can delete daemon durable %s: missing %s", fixed, subject)
			}
		}
	}
}

func TestProtectedConsumerNamesHoldEachDaemonDurable(t *testing.T) {
	for _, project := range []string{"INFRA", "LEGION"} {
		t.Run(project, func(t *testing.T) {
			consumers, err := natsgrant.DaemonConsumers(project)
			if err != nil {
				t.Fatal(err)
			}
			pc, err := natsgrant.NewProtectedConsumers([]string{project}, []string{"m"})
			if err != nil {
				t.Fatal(err)
			}
			names := consumernames.DaemonDurables(project)
			grant := pc.Deny(natsgrant.Listener("m"), natsgrant.SessionListenerOwner("m"))
			for _, consumer := range consumers {
				// The private wake reader is the %2 alternate of its family name (projectWakeName).
				name := consumer.Name
				if name == projectWakeName(project, true) {
					name = projectWakeName(project, false)
				}
				if !slices.Contains(names, name) {
					t.Errorf("daemon durable %s absent from its family: %v", consumer.Name, names)
				}
				for _, fixed := range []string{name, name + "%2"} {
					deny := "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS." + fixed
					if !slices.Contains(grant.PublishDeny, deny) {
						t.Errorf("listener can delete daemon durable %s: missing %s", fixed, deny)
					}
				}
			}
		})
	}
}

func TestABootedDaemonWithItsWakeTrustRecordOpensTheNamedDurables(t *testing.T) {
	t.Parallel()
	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, wakeTestConfig())
	pool := migratedPool(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.WakeTrustFile = filepath.Join(t.TempDir(), "wake-trust.json")
	boundary := publishWakeTestFact(t, js, wakeTestPrivate, "before-mount")
	writeWakeTrustRecord(t, spec.WakeTrustFile, wakeTestRecord(boundary.Sequence))
	openIntake(t, js, pool, spec).Close()

	want := []string{privateWakeReader}
	for _, row := range daemonDurableNames {
		if row.atBoot {
			want = append(want, row.name)
		}
	}
	slices.Sort(want)
	held := consumerNames(t, stream)
	if !slices.Equal(held, want) {
		t.Fatalf("the booted daemon holds %q, want %q", held, want)
	}
	for _, reader := range []struct{ name, filter string }{
		{"legion-go-CAPTURE-wake-project", "notifications.legion.capture.wake"},
		{privateWakeReader, wakeTestPrivate},
	} {
		var readers []string
		for _, name := range held {
			if info := heldInfo(t, stream, name); info != nil && info.Config.FilterSubject == reader.filter {
				readers = append(readers, name)
			}
		}
		if !slices.Equal(readers, []string{reader.name}) {
			t.Errorf("the durables reading %s = %q, want %s", reader.filter, readers, reader.name)
		}
	}
}

// TestIntakeSpellsNoConsumerNameItself keeps each name that the intake opens in consumernames, whose
// DaemonDurables the protected inventory reads. The probes of scoped_read.go, each a durable's logical
// name and a suffix that begins with -probe, are the exception: no inventory holds them.
func TestIntakeSpellsNoConsumerNameItself(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		read++
		for _, literal := range spelledConsumerNames(t, file, nil) {
			t.Errorf("%s spells the consumer name %s: take it from consumernames", file, literal)
		}
	}
	if read == 0 {
		t.Fatal("no Go source of the package was read")
	}
	planted := "package intake\nfunc planted(project string) string { return \"legion-go-\" + project + \"-planted\" }\n"
	if got := spelledConsumerNames(t, "planted.go", planted); !slices.Equal(got, []string{`"legion-go-"`}) {
		t.Fatalf("the read of a source that spells a consumer name found %q", got)
	}
}

func spelledConsumerNames(t *testing.T, file string, source any) []string {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var spelled []string
	ast.Inspect(parsed, func(node ast.Node) bool {
		if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING && strings.Contains(literal.Value, "legion-go-") {
			spelled = append(spelled, literal.Value)
		}
		return true
	})
	return spelled
}
