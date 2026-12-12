//go:build natslive

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/catchup"
)

// The Deployment envoy-infra's gcp:ClusteredNatsHub renders to run this command, recorded byte
// for byte by that component's own golden test: catchupDeploymentRead is its path from this
// package's directory, and catchupDeploymentPath the same file from the repository root, for a
// failure read in CI. The component lives in packages/envoy/infra, a Go module of its own that
// cannot import this program, so this test reads what it renders rather than calling it.
const (
	catchupDeploymentRead = "../../infra/gcp/testdata/clustered-hub-catchup-deployment.golden"
	catchupDeploymentPath = "packages/envoy/infra/gcp/testdata/clustered-hub-catchup-deployment.golden"
	// catchupPodContainer is the container of that pod which runs this command.
	catchupPodContainer = "catchup"
	// catchupPodGraceMargin is the component's clusteredHubCatchupGraceMarginSeconds, which this
	// module cannot import: the seconds the pod's grace keeps past the drain limit for the kubelet's
	// own latency in sending SIGTERM, the container's teardown and a late tick on a loaded node.
	// The drain itself is bounded: serviceboot.Run returns at the drain limit and the program exits.
	catchupPodGraceMargin = 10 * time.Second
)

// catchupPodDeployment is as much of the rendered Deployment as this test reads. Every pointer is
// nil when the golden does not carry that field, which is a failure here rather than a zero.
type catchupPodDeployment struct {
	Spec *struct {
		Template *struct {
			Spec *struct {
				TerminationGracePeriodSeconds *int `json:"terminationGracePeriodSeconds"`
				Containers                    []struct {
					Name    string   `json:"name"`
					Command []string `json:"command"`
					Env     []struct {
						Name  string  `json:"name"`
						Value *string `json:"value"`
					} `json:"env"`
					Lifecycle *struct {
						PreStop *struct {
							Exec *struct {
								Command []string `json:"command"`
							} `json:"exec"`
						} `json:"preStop"`
					} `json:"lifecycle"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

// TestTheCatchupPodGraceCoversTheDrainLimit holds the Kubernetes side of the drain limit, which
// nothing else does: the pod gcp renders is the runtime that grants these seconds, its grace is
// written as a number in another Go module's component, and this test holds that number to the
// drain limit this program takes from the environment the same pod gives it. The kubelet runs a
// preStop hook, where there is one, and the program's drain inside the one
// terminationGracePeriodSeconds, and sends SIGTERM only once the hook returns, so the seconds left
// for the drain are the grace less the hook's sleep, and they must hold the drain limit and the
// margin the component names.
//
// The environment is read by catchup.ReadSettings, the program's own reader, so the drain limit
// is the one envoy-catchup takes from that pod, its default where the pod renders none. Every
// variable the pod renders must be a row of the program's table, since ReadSettings passes over a
// name it does not list, and a misspelt ENVOY_CATCHUP_DRAIN_LIMIT would leave the default in
// force. The pod's two seed files exist only in the pod, so each file row reads a seed this test
// writes in their place.
func TestTheCatchupPodGraceCoversTheDrainLimit(t *testing.T) {
	t.Parallel()
	golden, err := os.ReadFile(catchupDeploymentRead)
	if err != nil {
		t.Fatalf("read %s, the Deployment gcp renders for this command: %v", catchupDeploymentPath, err)
	}
	var deployment catchupPodDeployment
	if err := json.Unmarshal(golden, &deployment); err != nil {
		t.Fatalf("parse %s as the Deployment JSON it records: %v", catchupDeploymentPath, err)
	}
	if deployment.Spec == nil || deployment.Spec.Template == nil || deployment.Spec.Template.Spec == nil {
		t.Fatalf("%s carries no spec.template.spec", catchupDeploymentPath)
	}
	pod := deployment.Spec.Template.Spec
	if pod.TerminationGracePeriodSeconds == nil {
		t.Fatalf("%s carries no terminationGracePeriodSeconds; this test cannot tell whether the pod covers the drain limit", catchupDeploymentPath)
	}

	rows := map[string]string{}
	for _, row := range catchup.Settings() {
		rows[row.Name] = row.Type
	}
	read, wait := 0, 0
	var environ []string
	for _, c := range pod.Containers {
		if c.Name != catchupPodContainer {
			continue
		}
		read++
		if len(c.Command) == 0 || filepath.Base(c.Command[0]) != name {
			t.Fatalf("container %s in %s runs %q, not %s; this test holds the grace of the pod that runs this command", c.Name, catchupDeploymentPath, c.Command, name)
		}
		if c.Lifecycle != nil && c.Lifecycle.PreStop != nil {
			hook := c.Lifecycle.PreStop.Exec
			if hook == nil || len(hook.Command) != 2 || hook.Command[0] != "sleep" {
				t.Fatalf("the preStop hook of %s in %s is not a sleep of some seconds; this test reads the wait out of a sleep", c.Name, catchupDeploymentPath)
			}
			if wait, err = strconv.Atoi(hook.Command[1]); err != nil {
				t.Fatalf("the preStop sleep of %s in %s waits %q, which is no whole number of seconds: %v", c.Name, catchupDeploymentPath, hook.Command[1], err)
			}
		}
		for _, v := range c.Env {
			kind, ok := rows[v.Name]
			if !ok {
				t.Fatalf("%s renders %s, which is no setting of envoy-catchup's table (catchup.Settings), so the program never reads it", catchupDeploymentPath, v.Name)
			}
			if v.Value == nil {
				t.Fatalf("%s renders %s with no value", catchupDeploymentPath, v.Name)
			}
			value := *v.Value
			if kind == "file" {
				value = writeSeedFile(t, v.Name)
			}
			environ = append(environ, v.Name+"="+value)
		}
	}
	if read != 1 {
		t.Fatalf("%s has %d containers named %s, where it must have one: the container whose drain the grace covers", catchupDeploymentPath, read, catchupPodContainer)
	}
	values, err := catchup.ReadSettings(environ)
	if err != nil {
		t.Fatalf("envoy-catchup refuses the environment %s renders, so the pod never drains: %v", catchupDeploymentPath, err)
	}

	grace := *pod.TerminationGracePeriodSeconds
	left := time.Duration(grace-wait) * time.Second
	if margin := left - values.DrainLimit; margin != catchupPodGraceMargin {
		t.Fatalf("%s asks for %d seconds of termination grace and spends %d of them on the preStop sleep, leaving the drain %s where the program's drain limit, %s, is %s: a margin of %s where the component names %s. The pod grants the drain something other than the limit and the margin, so one of them is now wrong: whoever moves the drain limit moves the component's grace with it.",
			catchupDeploymentPath, grace, wait, left, catchup.DrainLimitSetting, values.DrainLimit, margin, catchupPodGraceMargin)
	}
	t.Logf("%s grants %s %d seconds of termination grace, spends %d on a preStop sleep and leaves the drain %s: the %s drain limit and the %s margin",
		catchupDeploymentPath, catchupPodContainer, grace, wait, left, values.DrainLimit, catchupPodGraceMargin)
}

// writeSeedFile writes a new user's nkey seed to a file of the test's own and returns its path, the
// value of setting, a file row of the table, in place of the pod's path.
func writeSeedFile(t *testing.T, setting string) string {
	t.Helper()
	user, err := nkeys.CreateUser()
	if err != nil {
		t.Fatalf("create the user whose seed %s names: %v", setting, err)
	}
	seed, err := user.Seed()
	if err != nil {
		t.Fatalf("read the seed %s names: %v", setting, err)
	}
	path := filepath.Join(t.TempDir(), setting)
	if err := os.WriteFile(path, seed, 0o600); err != nil {
		t.Fatalf("write the seed %s names: %v", setting, err)
	}
	return path
}
