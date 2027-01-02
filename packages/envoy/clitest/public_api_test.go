//go:build testhooks && linux

package clitest_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestPublicConformanceAPI(t *testing.T) {
	f := newFixtures(t)
	good := f.mustBuild(t, spec{pkg: "cmd/good"})
	normal := f.mustBuild(t, spec{pkg: "cmd/normal"})
	t.Run("SensitiveConformance", func(t *testing.T) {
		c, err := f.sensitiveCase(good.Binary, normal.Binary)
		if err != nil {
			t.Fatal(err)
		}
		t.Run("good", func(t *testing.T) { clitest.SensitiveConformance(t, good.Binary, c) })
		t.Run("case-recorder-without-endpoints", func(t *testing.T) {
			recorder := clitest.NewRecorder(t)
			plain := c
			plain.Endpoints, plain.Server, plain.Env = nil, recorder, []string{"FIXTURE_URL=" + recorder.URL()}
			clitest.SensitiveConformance(t, good.Binary, plain)
		})
		mutant := f.mustBuild(t, spec{pkg: "cmd/mutant", x: "main.mutant=first-word"})
		t.Run("faulty", func(t *testing.T) {
			f.wantChildFailure(t, childCase{Bin: mutant.Binary, Sensitive: &c}, `its output shows "t0k\"n"`)
		})
		t.Run("endpoints-and-case-server", func(t *testing.T) {
			f.wantChildFailure(t, childCase{Bin: good.Binary, Sensitive: &c, Recorder: "server"}, "the case gives both Endpoints and Case.Server", "UNKNOWN")
		})
		t.Run("env-names-an-endpoint", func(t *testing.T) {
			override := c
			override.Env = []string{"FIXTURE_URL=http://127.0.0.1:9"}
			f.wantChildFailure(t, childCase{Bin: good.Binary, Sensitive: &override}, "Case.Env sets FIXTURE_URL", "UNKNOWN")
		})
	})
	t.Run("ServerConformance", func(t *testing.T) {
		server := f.mustBuild(t, spec{pkg: "server/good"})
		early := f.mustBuild(t, spec{pkg: "server/mutant", x: "main.mutant=early"})
		c := serverCase()
		t.Run("good", func(t *testing.T) { clitest.ServerConformance(t, server.Binary, c) })
		t.Run("faulty", func(t *testing.T) {
			f.wantChildFailure(t, childCase{Bin: early.Binary, Server: &c}, "--nonsense: made 1 request(s), want none")
		})
	})
	t.Run("ReadBoundaryConformance", func(t *testing.T) {
		for _, pkg := range []string{"server/good", "cmd/planted"} {
			x := ""
			if pkg == "cmd/planted" {
				x = "main.plant=init:etc"
			}
			c, err := f.readCase(pkg, "static", f.mustBuild(t, spec{pkg: pkg, x: x}))
			if err != nil {
				t.Fatal(err)
			}
			if x == "" {
				t.Run("good", func(t *testing.T) { clitest.ReadBoundaryConformance(t, c) })
				continue
			}
			t.Run("faulty", func(t *testing.T) {
				f.wantChildFailure(t, childCase{ReadBoundary: &c}, "made calls beyond the baseline: ", "openat /etc/clitest-fixture.conf")
			})
		}
	})
}

type consumerEntry struct {
	Bin          string                    `json:",omitempty"`
	Sensitive    *clitest.SensitiveCase    `json:",omitempty"`
	Server       *clitest.ServerCase       `json:",omitempty"`
	ReadBoundary *clitest.ReadBoundaryCase `json:",omitempty"`
	Want         string                    `json:",omitempty"`
}

func TestPublicCrossModuleConformanceAPI(t *testing.T) {
	f := newFixtures(t)
	good := f.mustBuild(t, spec{pkg: "cmd/good"})
	normal := f.mustBuild(t, spec{pkg: "cmd/normal"})
	mutant := f.mustBuild(t, spec{pkg: "cmd/mutant", x: "main.mutant=cobra-help"})
	server := f.mustBuild(t, spec{pkg: "server/good"})
	loose := f.mustBuild(t, spec{pkg: "server/mutant", x: "main.mutant=loose"})
	sensitive, err := f.sensitiveCase(good.Binary, normal.Binary)
	if err != nil {
		t.Fatal(err)
	}
	svc := serverCase()
	goodRead, err := f.readCase("server/good", "static", server)
	if err != nil {
		t.Fatal(err)
	}
	plantedRead, err := f.readCase("cmd/planted", "static", f.mustBuild(t, spec{pkg: "cmd/planted", x: "main.plant=args:cwd"}))
	if err != nil {
		t.Fatal(err)
	}
	doc := map[string]consumerEntry{
		"sensitive-good":       {Bin: good.Binary, Sensitive: &sensitive},
		"sensitive-faulty":     {Bin: mutant.Binary, Sensitive: &sensitive, Want: `help "t0k\"n with space": exit 0, want 2`},
		"server-good":          {Bin: server.Binary, Server: &svc},
		"server-faulty":        {Bin: loose.Binary, Server: &svc, Want: "clitest-positional: exit 0, want 2"},
		"read-boundary-good":   {ReadBoundary: &goodRead},
		"read-boundary-faulty": {ReadBoundary: &plantedRead, Want: "made calls beyond the baseline: "},
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	fixtures := filepath.Join(t.TempDir(), "fixtures.json")
	if err := os.WriteFile(fixtures, data, 0o600); err != nil {
		t.Fatal(err)
	}
	consumer := filepath.Join(testcheckout.Dir(t), "testdata", "consumer")
	cmd := exec.CommandContext(f.ctx, f.goCommand, "test", "-count=1", "-v", "-timeout=20m", "./...")
	cmd.Dir = consumer
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0", "GO_TEST_WRAP=0", "CLITEST_CONSUMER_FIXTURES="+fixtures)
	out, err := cmd.CombinedOutput()
	t.Logf("GOWORK=off go test -count=1 -v ./..., in %s:\n%s", consumer, out)
	if err != nil {
		t.Fatalf("the consumer module's test failed: %v", err)
	}
	for _, name := range []string{
		"sensitive-good", "sensitive-faulty", "sensitive-case-recorder", "sensitive-endpoints-and-case-server", "sensitive-env-names-an-endpoint",
		"server-good", "server-faulty", "read-boundary-good", "read-boundary-faulty",
	} {
		if !strings.Contains(string(out), "--- PASS: TestConsumer/"+name+" ") {
			t.Errorf("the consumer module reports no pass of TestConsumer/%s: UNKNOWN", name)
		}
	}
	if n := strings.Count(string(out), "the child test failed as it must: "); n != 5 {
		t.Errorf("the consumer module saw %d child tests fail as they must, want 5", n)
	}
}
