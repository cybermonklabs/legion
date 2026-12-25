"""Adds the rework guard's reasons for main's close gate (architect's ruling, Envoy cc2753f1)."""
import pathlib
p = pathlib.Path('packages/envoy/internal/dispatch/api/write_attempt_rework_test.go')
t = p.read_text()
gh = "Reads GitHub for the close gate before the write transaction begins; a repeat changes nothing on GitHub."
later = "a repeat reads GitHub again and records the later read, as any later read does."
entries = [
 ('"api", "server.readCloseChecks"', "Reads the issue's checks for the close gate outside the attempt; what that read records caches what its GitHub reads found, stamped with each read's time (branch_commits, pull_request_heads, commit_pull_reads), and " + later),
 ('"api", "server.scanLegacyCIRuns"', gh),
 ('"api", "server.readLegacyMoveRegistration"', "Reads the listener's registry over HTTP before the write transaction begins; a repeat changes nothing there."),
 ('"delivery", "readRepository"', gh),
 ('"delivery", "askGitHubCommitOnBranch"', gh),
 ('"delivery", "Branches.commitHolds"', gh),
 ('"delivery", "readThroughRowKey"', gh),
 ('"delivery", "Attributor.readPullRequestHead"', gh),
 ('"delivery", "Attributor.readOwnRepository"', gh),
 ('"delivery", "recordBranchComparison"', "Records outside the attempt what its GitHub read found, stamped with that read's time (branch_commits on (repo, branch, sha)); " + later),
 ('"delivery", "execDiscoveryWrite"', "Records outside the attempt what a GitHub read found, stamped with that read's time (commit_pull_reads on (repo, sha), commit_holds on (repo, commit_sha, merge_sha), pull_request_heads' checked_at, pull_request_link_reads on (repo, number)); " + later + " A repeat advances a link read's generation as a later refused read does, and wakes the readers again; they read what is stored."),
 ('"delivery", "Attributor.freshPullRequestHead"', "Records outside the attempt what its GitHub read of the pull request found, stamped with that read's time (pull_request_heads on (repo, number)); " + later),
 ('"delivery", "StoreCommitPulls"', "Records outside the attempt the pull requests its GitHub read of a commit found, stamped with that read's time (pull_request_heads on (repo, number)); " + later),
]
end = t.index('\n}\n', t.index('var attemptReworkReasons'))
lines = ''.join(f'\n\t{{{k}}}: "{v}",' for k, v in entries)
for k, _ in entries:
    assert '{' + k + '}' not in t, k
t = t[:end] + lines + t[end:]
p.write_text(t)
print('added', len(entries))

g = pathlib.Path('packages/envoy/internal/dispatch/api/module_graph_test.go')
s = g.read_text()
old = 'var unlinkedHarnesses = []string{guardDispatch + "legion/legionbench"}'
if old in s:
    g.write_text(s.replace(old, 'var unlinkedHarnesses = []string{guardDispatch + "legion/legionbench", guardDispatch + "store/storetest/listseed"}'))
    print('listseed added to unlinkedHarnesses')
else:
    print('SKIP unlinkedHarnesses (absent)')
