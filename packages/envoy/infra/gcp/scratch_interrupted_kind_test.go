//go:build hubkind

package gcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/auto/optrefresh"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optup"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/natschart"
)

func processes(match func(argv []string) bool) []int {
	var found []int
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range dirs {
		text, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil {
			continue
		}
		if argv := strings.Split(string(text), "\x00"); match(argv) {
			pid, _ := strconv.Atoi(filepath.Base(dir))
			found = append(found, pid)
		}
	}
	return found
}

func TestScratchInterruptedDeploy(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	scratchAwait = true
	h := newKindHub(t, kindNamespace)
	fileA := func() *gcp.ClusteredNatsHubArgs { return h.args(accountsHub("example.a")) }
	fileB := func() *gcp.ClusteredNatsHubArgs { return h.args(accountsHub("example.b")) }
	name := func(args *gcp.ClusteredNatsHubArgs) string {
		settings, err := gcp.ResolveClusteredNatsHub(args)
		require.NoError(t, err)
		name, err := hubfile.ConfigMapName(kindHubName, []byte(settings.AuthConf))
		require.NoError(t, err)
		return name
	}
	a, b := name(fileA()), name(fileB())
	require.NotEqual(t, a, b)
	letter := func(text string) string {
		return fmt.Sprintf("a=%v b=%v", strings.Contains(text, a), strings.Contains(text, b))
	}
	now := func() string {
		file, err := hubfile.Now(t.Context(), h.client, h.namespace, kindHubName)
		require.NoError(t, err)
		return file.ConfigMap
	}
	up := func(what string, args *gcp.ClusteredNatsHubArgs) error {
		ctx, cancel := context.WithTimeout(t.Context(), 11*time.Minute)
		defer cancel()
		h.hubStack.args = args
		began := time.Now()
		result, err := h.stack.Up(ctx, optup.Parallel(4))
		text := "passes"
		if err != nil {
			text = "fails"
			for _, line := range strings.Split(err.Error(), "\n") {
				if strings.Contains(line, "error") || strings.Contains(line, "locked") || strings.Contains(line, "cancel") || strings.Contains(line, "imed out") || strings.Contains(line, "warning") {
					text += "\n      " + strings.TrimSpace(line)
				}
			}
		}
		t.Logf("SCRATCH   %s: %s after %s, changes %v", what, text, time.Since(began).Round(time.Second), result.Summary.ResourceChanges)
		return err
	}
	var urn string
	recorded := func() {
		state, err := h.stack.Export(t.Context())
		require.NoError(t, err)
		var held struct {
			Resources []struct {
				URN, Type       string
				Inputs, Outputs json.RawMessage
				InitErrors      []string
			}
			PendingOperations []struct {
				Type     string
				Resource struct{ URN string }
			} `json:"pending_operations"`
		}
		require.NoError(t, json.Unmarshal(state.Deployment, &held))
		for _, r := range held.Resources {
			if r.Type == "kubernetes:apps/v1:StatefulSet" {
				urn = r.URN
				t.Logf("SCRATCH   Pulumi's record: inputs %s, outputs %s, init errors %q, pending %+v", letter(string(r.Inputs)), letter(string(r.Outputs)), r.InitErrors, held.PendingOperations)
			}
		}
	}

	require.NoError(t, up("the hub is made with A", fileA()))
	require.Equal(t, a, now())
	recorded()

	for _, c := range []struct {
		name      string
		signal    syscall.Signal
		partition int
		timeout   string
	}{
		{"cancelled by one SIGINT", syscall.SIGINT, 0, ""},
		{"killed", syscall.SIGKILL, 0, ""},
		{"timed out", 0, 2, "60"},
	} {
		t.Logf("SCRATCH case: a deploy of B that is %s", c.name)
		h.partition, scratchTimeout = c.partition, c.timeout
		done := make(chan error, 1)
		go func() { done <- up("the deploy of B", fileB()) }()
		until := time.Now().Add(3 * time.Minute)
		for now() != b {
			require.True(t, time.Now().Before(until), "the deploy never wrote B")
			time.Sleep(200 * time.Millisecond)
		}
		time.Sleep(5 * time.Second)
		if c.signal != 0 {
			pids := processes(func(argv []string) bool {
				return filepath.Base(argv[0]) == "pulumi" && len(argv) > 1 && strings.Contains(strings.Join(argv, " "), " up ")
			})
			require.Len(t, pids, 1)
			require.NoError(t, syscall.Kill(pids[0], c.signal))
			if c.signal == syscall.SIGKILL {
				for _, pid := range processes(func(argv []string) bool {
					return strings.HasPrefix(filepath.Base(argv[0]), "pulumi-resource-kubernetes")
				}) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
		require.Error(t, <-done)
		h.partition, scratchTimeout = 0, ""
		recorded()

		err := up("a deploy of A alone", fileA())
		if err != nil && strings.Contains(err.Error(), "locked") {
			t.Logf("SCRATCH   the stack is locked: pulumi cancel gives %v", h.stack.Cancel(t.Context()))
			err = up("a deploy of A after pulumi cancel", fileA())
		}
		t.Logf("SCRATCH   then the StatefulSet names %s", letter(now()))
		if now() != a {
			_, err = h.stack.Refresh(t.Context(), optrefresh.Target([]string{urn}))
			require.NoError(t, err)
			recorded()
			err = up("a deploy of A after a refresh of the StatefulSet", fileA())
			t.Logf("SCRATCH   then the StatefulSet names %s", letter(now()))
		}
		require.NoError(t, err)
		require.Equal(t, a, now())
	}
}
