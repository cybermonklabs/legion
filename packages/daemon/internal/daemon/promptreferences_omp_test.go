package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"

	"github.com/sjawhar/envoy/testcheckout"
)

func TestThePromptReferenceProbeOnTheRealOhMyPi(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	noAgent := "finds no task agent thermonuclear-deep-review (dispatched by tester/omp/skills/legion-worker/SKILL.md)"
	noRubric := "finds no skill thermonuclear-deep-review (loaded by tester/omp/agents/thermonuclear-deep-review.md)"
	for _, testCase := range []struct {
		name          string
		agent, rubric bool
		settings      string
		refusal       string
	}{
		{name: "the files hold the agent and its rubric", agent: true, rubric: true},
		{name: "the files hold no agent", rubric: true, refusal: noAgent},
		{name: "the files hold no rubric", agent: true, refusal: noRubric},
		{name: "a profile that disables the rubric", agent: true, rubric: true,
			settings: "disabledExtensions:\n  - skill:thermonuclear-deep-review\n", refusal: noRubric},
		{name: "a profile that ignores the rubric", agent: true, rubric: true,
			settings: "skills:\n  ignoredSkills:\n    - thermonuclear-deep-review\n", refusal: noRubric},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			dir := testbin.OMPDirForChild(t)
			home := filepath.Join(dir, "home")
			testbin.OMPHome(t, omp, home)
			staged := referenceRoleFiles(t, dir, testCase.agent, testCase.rubric)
			agentDir := filepath.Join(home, ".omp", "profiles", "legion", "agent")
			mkdir(t, agentDir)
			for name, content := range map[string]string{
				"models.yml": "providers:\n  operator:\n    baseUrl: http://127.0.0.1:9\n    auth: apiKey\n    api: anthropic-messages\n" +
					"    apiKey: unused\n    models:\n      - id: probe-test\n        name: Probe test\n",
				"config.yml": "modelRoles:\n  default: operator/probe-test\n",
			} {
				if err := os.WriteFile(filepath.Join(agentDir, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			environ := []string{"HOME=" + home, "TMPDIR=" + dir, "OMP_PROFILE=legion", "PATH=/usr/local/bin:/usr/bin:/bin", "AWS_EC2_METADATA_DISABLED=true"}
			if testCase.settings != "" {
				config, err := os.OpenFile(filepath.Join(agentDir, "config.yml"), os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := config.WriteString(testCase.settings); err != nil {
					t.Fatal(err)
				}
				if err := config.Close(); err != nil {
					t.Fatal(err)
				}
			}
			env := map[string]string{}
			for _, pair := range environ {
				name, value, _ := strings.Cut(pair, "=")
				env[name] = value
			}
			log := slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
			references := promptrefs.New()
			references.Text("roles/tester.md", []byte("Follow skill://legion-worker.\n"))
			err := ProbeImage(context.Background(), ImageProbe{Omp: shellprefix.Word(omp), Env: env, WorkDir: dir, RoleFiles: staged,
				RoleReferences: references, Log: log, probeTempDir: dir})

			switch {
			case testCase.refusal == "" && err != nil:
				t.Fatalf("ProbeImage = %v, want every probe to pass", err)
			case testCase.refusal != "" && (err == nil || !strings.Contains(err.Error(), testCase.refusal)):
				t.Fatalf("ProbeImage = %v, want the refusal to say %q", err, testCase.refusal)
			case testCase.refusal != "" && strings.Contains(err.Error(), "scout"):
				t.Errorf("ProbeImage = %v, which names scout, a bundled agent Oh My Pi finds", err)
			case testCase.refusal != "" && strings.Contains(err.Error(), "legion-worker (loaded by"):
				t.Errorf("ProbeImage = %v, which names legion-worker, a skill the files hold", err)
			}
		})
	}
}
