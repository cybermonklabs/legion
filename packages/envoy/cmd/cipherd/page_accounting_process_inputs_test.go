//go:build hotreadsprocess

package main

//ci:builds packages/envoy ./cmd/cipherd ./cmd/dispatch ./cmd/dev-oidc-issuer ./cmd/listener ./cmd/cipher ./cmd/cipher-helper ./internal/testnats/cmd/natsd ./cmd/natsprobe pageAccountingBuild retains the existing supplied-binary stack and disposable candidate mutations
//ci:reads packages/envoy/** pageAccountingBuild copies exact module sources and records each executable's build and source identity

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

type pageAccountingInput struct {
	Label     string                   `json:"label"`
	Root      string                   `json:"source_root"`
	Parent    string                   `json:"source_parent_commit"`
	Candidate string                   `json:"candidate_sha256"`
	Effective string                   `json:"effective_sha256"`
	Source    string                   `json:"retained_source"`
	Files     map[string]string        `json:"source_files"`
	Binaries  map[string]pendingBinary `json:"binaries"`
	MustFail  string                   `json:"must_fail"`
}
type pageAccountingMutation struct{ label, reason, before, after string }

func pageAccountingMutations() []pageAccountingMutation {
	return []pageAccountingMutation{
		{"history_scan", "selection_budget", "rows, err := tx.Query(ctx, query, args...)", "query = `with accounting_history as materialized (select count(*) n from credential_requests) select q.* from (` + query + `) q cross join accounting_history h where h.n>=0`; rows, err := tx.Query(ctx, query, args...)"},
		{"per_id_loading", "per_id_loading", "visible, err := m.pendingRows(ctx, login, states, load, []any{ids}, &pendingScan{tx: tx})", "for _, id := range ids { if _, err := tx.Exec(ctx, load, []string{id}); err != nil { return nil, nil, err } }; visible, err := m.pendingRows(ctx, login, states, load, []any{ids}, &pendingScan{tx: tx})"},
		{"drop_loading_from_total", "drop_loading_from_total", "", ""},
		{"multiply_denominator", "multiply_denominator", "", ""},
		{"second_visible_lookahead", "candidate_row_trace", "pendingCandidates(ctx, tx, identities, states, key, limit+1)", "pendingCandidates(ctx, tx, identities, states, key, limit+2)"},
		{"second_selection_batch", "second_selection_batch", "candidates, generation, ready, err := pendingCandidates(ctx, tx, identities, states, key, limit+1)", "if _, _, _, err := pendingCandidates(ctx, tx, identities, states, key, limit+1); err != nil { return nil, nil, err }; candidates, generation, ready, err := pendingCandidates(ctx, tx, identities, states, key, limit+1)"},
		{"empty_cursor_on_short_page", "traversal_equality", "next := encodePendingCursor(candidates[len(candidates)-1].key(), login, states)\n\treturn visible, &next, nil", "_ = encodePendingCursor(candidates[len(candidates)-1].key(), login, states)\n\treturn visible, new(string), nil"},
		{"delete_overdue_membership_on_dismiss", "no_state_equality", "", ""},
		{"delay_interval_until_sweep", "exact_boundary", "", ""},
		{"disable_old_writer_trigger", "final_equality", "", ""},
		{"stale_backfill_resurrect", "final_equality", "", ""},
		{"changed_tenfold_stream", "cross_scale_fixed_list", "", ""},
		{"dropped_membership_indexes", "selection_budget", "", ""},
	}
}
func pageAccountingBuildEnv(t *testing.T) []string {
	return append(pendingEnv(t), "GOWORK=off", "GOFLAGS=-p=2", "GOPROXY=off", "GOSUMDB=off")
}
func pageAccountingBuild(t *testing.T, root, out string) {
	t.Helper()
	candidate, _ := pendingSource(t, root, "")
	labels := append([]pageAccountingMutation{{label: "head"}}, pageAccountingMutations()...)
	var head pageAccountingInput
	for _, mutation := range labels {
		dir := filepath.Join(out, mutation.label)
		bin := filepath.Join(dir, "bin")
		if err := os.MkdirAll(bin, 0700); err != nil {
			t.Fatal(err)
		}
		module := head.Source
		if mutation.label == "head" || mutation.before != "" {
			module = filepath.Join(dir, "source/packages/envoy")
			if err := os.MkdirAll(module, 0700); err != nil {
				t.Fatal(err)
			}
			copyRuntimeModule(t, filepath.Join(root, "packages/envoy"), module)
			if mutation.before != "" {
				path := filepath.Join(module, "internal/cipher/requests/pending_page.go")
				raw, err := os.ReadFile(path)
				if err != nil || bytes.Count(raw, []byte(mutation.before)) != 1 {
					t.Fatal("page-accounting mutation must match once: ", mutation.label)
				}
				if err := os.WriteFile(path, bytes.Replace(raw, []byte(mutation.before), []byte(mutation.after), 1), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		effective, files := membershipModuleDigest(t, module)
		m := pageAccountingInput{Label: mutation.label, Root: root, Parent: releaseGit(t, root, "rev-parse", "HEAD"), Candidate: candidate, Effective: effective, Source: module, Files: files, Binaries: map[string]pendingBinary{}, MustFail: mutation.reason}
		for _, program := range pendingPrograms {
			to := filepath.Join(bin, program.name)
			if mutation.label != "head" && (program.name != "broker" || mutation.before == "") {
				pendingCopy(t, filepath.Join(out, "head/bin", program.name), to)
				m.Binaries[program.name] = head.Binaries[program.name]
				continue
			}
			flags := []string{"-trimpath", "-ldflags", "-X main.buildCommit=source-sha256-" + effective}
			built := cmdtest.BuildCommand(t, cmdtest.Command{Name: "page-accounting-" + mutation.label + "-" + program.name, Dir: module, Target: program.target, Env: pageAccountingBuildEnv(t), Flags: flags})
			pendingCopy(t, built, to)
			m.Binaries[program.name] = pendingBinaryInfo(t, to, module, pendingBuildArgv(built, "", program.target, flags))
		}
		if mutation.label == "head" {
			cmd := exec.Command("go", "test", "-tags=hotreadsprocess", "-c", "-o", filepath.Join(bin, "driver"), "./cmd/cipherd")
			cmd.Dir, cmd.Env = module, pageAccountingBuildEnv(t)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("page-accounting driver build: %v\n%s", err, output)
			}
			m.Binaries["driver"] = pendingBinaryInfo(t, filepath.Join(bin, "driver"), module, cmd.Args)
			head = m
		} else {
			pendingCopy(t, filepath.Join(out, "head/bin/driver"), filepath.Join(bin, "driver"))
			m.Binaries["driver"] = head.Binaries["driver"]
		}
		pendingJSON(t, filepath.Join(dir, "manifest.json"), m)
	}
	if after, _ := pendingSource(t, root, ""); after != candidate {
		t.Fatal("source changed during page-accounting build")
	}
}
func pageAccountingLoad(t *testing.T, root, inputs, label string) pageAccountingInput {
	t.Helper()
	var m pageAccountingInput
	pendingReadJSON(t, filepath.Join(inputs, "manifest.json"), &m)
	candidate, _ := pendingSource(t, root, "")
	effective, files := membershipModuleDigest(t, m.Source)
	if m.Label != label || m.Root != root || m.Candidate != candidate || m.Effective != effective || membershipMapDigest(files) != membershipMapDigest(m.Files) {
		t.Fatal("page-accounting source identity mismatch")
	}
	allowed := label == "head" && m.MustFail == ""
	for _, mutation := range pageAccountingMutations() {
		allowed = allowed || mutation.label == label && mutation.reason == m.MustFail
	}
	if !allowed {
		t.Fatal("undeclared page-accounting control")
	}
	names := []string{"driver"}
	for _, program := range pendingPrograms {
		names = append(names, program.name)
	}
	for _, name := range names {
		if b, ok := m.Binaries[name]; !ok || pendingDigest(t, filepath.Join(inputs, "bin", name)) != b.SHA256 {
			t.Fatal("page-accounting executable identity mismatch: ", name)
		}
	}
	driver, err := os.Executable()
	if err != nil || pendingDigest(t, driver) != m.Binaries["driver"].SHA256 {
		t.Fatal("run retained page-accounting bin/driver")
	}
	return m
}

// The retained real-peer controls run before loading the large corpus. A build
// or numeric-validator pass cannot stand in for their runtime evidence.
func pageAccountingEpochPreflight(t *testing.T, e *pageAccountingEvidence, inputs, out, admin string) {
	t.Helper()
	controlOut := filepath.Join(out, "epoch-controls")
	cmd := exec.Command(filepath.Join(inputs, "bin/driver"), "-test.run=^TestPageAccountingEpochControls$", "-test.count=1", "-test.parallel=1", "-test.timeout=10m", "-test.v")
	cmd.Env = append(pendingEnv(t), "AUDIT_BINARIES="+filepath.Join(inputs, "bin"), "PAGE_ACCOUNTING_GUARD_CAPTURE="+controlOut, "BROKER_TEST_DATABASE_URL="+admin)
	raw, err := cmd.CombinedOutput()
	exit := -1
	if cmd.ProcessState != nil {
		exit = cmd.ProcessState.ExitCode()
	}
	if writeErr := os.WriteFile(filepath.Join(out, "epoch-controls.log"), raw, 0600); writeErr != nil {
		t.Fatal(writeErr)
	}
	e.write(t, map[string]any{"kind": "epoch-validity-controls", "command": cmd.Args, "exit_code": exit, "output_file": "epoch-controls.log", "raw_evidence": filepath.Join(controlOut, "epoch-controls.jsonl")})
	if err != nil {
		t.Fatal("real-peer epoch validity controls failed; retained output: ", filepath.Join(out, "epoch-controls.log"))
	}
}
