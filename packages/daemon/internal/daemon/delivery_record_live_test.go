//go:build e2e

package daemon

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type deliveryRecordSetup struct {
	dispatch  string
	headers   map[string]string
	scenario  string
	main      string
	person    string
	daemonLog string
	storeDSN  string
	legion    string
	omp       string
	git       string
	suffix    string
	legionPRs []int
}

type deliveryRecord struct {
	t     *testing.T
	root  string
	state string
}

func newDeliveryRecord(t *testing.T, setup deliveryRecordSetup) *deliveryRecord {
	t.Helper()
	d := &deliveryRecord{t: t, root: proofCheckoutRoot(t), state: filepath.Join(t.TempDir(), "delivery-record")}
	if err := os.MkdirAll(d.state, 0o700); err != nil {
		t.Fatalf("make the delivery record's state: %v", err)
	}
	names := make([]string, 0, len(setup.headers))
	for name := range setup.headers {
		names = append(names, name)
	}
	sort.Strings(names)
	var lines strings.Builder
	for _, name := range names {
		lines.WriteString(name + ": " + setup.headers[name] + "\n")
	}
	headerFile := filepath.Join(filepath.Dir(d.state), "delivery-record-headers")
	if err := os.WriteFile(headerFile, []byte(lines.String()), 0o600); err != nil {
		t.Fatalf("write the delivery record's headers: %v", err)
	}
	args := []string{"init", "--state", d.state, "--dispatch", setup.dispatch, "--header-file", headerFile,
		"--scenario", setup.scenario, "--main", setup.main, "--person", setup.person}
	if run := os.Getenv(rigRunEnv); run != "" {
		args = append(args, "--run-mark", run)
	}
	if setup.storeDSN != "" {
		dsnFile := filepath.Join(filepath.Dir(d.state), "delivery-record-store-dsn")
		if err := os.WriteFile(dsnFile, []byte(setup.storeDSN+"\n"), 0o600); err != nil {
			t.Fatalf("write the delivery record's store DSN: %v", err)
		}
		args = append(args, "--store-dsn-file", dsnFile)
	}
	for flag, value := range map[string]string{"--daemon-log": setup.daemonLog, "--legion": setup.legion, "--omp": setup.omp,
		"--git": setup.git, "--suffix": setup.suffix} {
		if value != "" {
			args = append(args, flag, value)
		}
	}
	if len(setup.legionPRs) > 0 {
		args = append(args, "--legion-checkout", d.root)
		for _, pr := range setup.legionPRs {
			args = append(args, "--legion-pr", strconv.Itoa(pr))
		}
	}
	d.run(args...)
	return d
}

func (d *deliveryRecord) run(args ...string) {
	d.t.Helper()
	cmd := exec.CommandContext(testwait.Context(d.t), "bun", append([]string{filepath.Join(d.root, "scripts", "e2e", "lib", "delivery-record.ts")}, args...)...)
	cmd.Dir = d.root
	if out, err := cmd.CombinedOutput(); err != nil {
		d.t.Fatalf("delivery-record %s: %v\n%s", args[0], err, out)
	}
}

func (d *deliveryRecord) issue(name, key string) {
	d.t.Helper()
	d.run("issue", "--state", d.state, "--name", name, "--key", key)
}

func (d *deliveryRecord) move(move map[string]any) {
	d.t.Helper()
	body, err := json.Marshal(move)
	if err != nil {
		d.t.Fatalf("encode the move %v: %v", move["name"], err)
	}
	d.run("move", "--state", d.state, "--move", string(body))
}

func (d *deliveryRecord) write(out string) {
	d.t.Helper()
	d.run("record", "--state", d.state, "--out", out)
	d.t.Logf("delivery record: %s", out)
}
