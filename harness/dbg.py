"""Leaves the retirement's catch-up out and the other step's catch-up queued, and prints each catch-up as it is told."""
import pathlib, subprocess
root = pathlib.Path("packages/daemon/internal/daemon")
def sub(name, old, new):
    path = root / name; text = path.read_text(); assert text.count(old) == 1, (name, old); path.write_text(text.replace(old, new))
sub("kept_task_store.go", "err != nil || !released {\n", "err != nil || !released || released {\n")
sub("both_steps_replaced_start_test.go", "\t\t\theard := r.hearsTheCatchUps()\n\t\t\tr.wantOwed(\"once the other step's catch-up was told\", \"criteria 7/8 held\")\n", "\t\t\tvar heard []string\n")
sub("both_steps_replaced_start_test.go", "\t\theard = append(heard, noticeText(r.t, rows[0]))\n", "\t\tfor _, row := range rows {\n\t\t\tr.t.Logf(\"ROW %d %s OWED %q\", row.ID, row.Payload, r.owedApprovals())\n\t\t}\n\t\theard = append(heard, noticeText(r.t, rows[0]))\n")
run = subprocess.run(["go", "test", "./internal/daemon", "-run", "^TestBothKeptApprovalsReachTheArchitectOnce$/a_newer_task", "-count", "1", "-v"], cwd="packages/daemon", capture_output=True, text=True)
print("\n".join(line for line in run.stdout.splitlines() if "ROW" in line or "_test.go" in line or "---" in line))
