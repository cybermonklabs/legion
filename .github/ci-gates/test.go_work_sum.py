# The go_work_sum filter's gate: what job test reads. The check sources no test-lib.sh.
GATE = harness("go_work_sum", "Check that every checksum a download in the root, envoy or tools workspace needs is committed",
        f"{SCRIPTS}/check-go-work-sum.sh", [
    ("go.work", "the root workspace: its use list names the modules the check copies"),
    ("go.work.sum", "the root workspace's hashes: a hash no committed file holds sends a download there "
                    "that needs it, such as the worker image's, to sum.golang.org, whose failure killed "
                    "job 138667218057"),
    (f"{DAEMON}/go.mod", "the daemon module's requirements, copied into the workspace for the download"),
    (f"{DAEMON}/go.sum", "the daemon module's hashes, copied beside its go.mod"),
    (f"{ENVOY}/go.mod", "the envoy module's requirements, copied into the workspace for the download"),
    (f"{ENVOY}/go.sum", "the envoy module's hashes, copied beside its go.mod"),
    (f"{ENVOY}/go.work", "the envoy module's own workspace: its use list names the module the check copies"),
    (f"{ENVOY}/go.work.sum", "the envoy workspace's hashes: a hash no committed file holds sends each go "
                             f"command run in {ENVOY} in workspace mode that needs it, such as the release "
                             "builds of envoy-listener and agent-secrets, to sum.golang.org, and Go writes "
                             "the hash into the tracked file"),
    ("tools/go.mod", "the tools module's requirements, copied into its workspace for the download"),
    ("tools/go.sum", "the tools module's hashes, copied beside its go.mod"),
    ("tools/go.work", "the tools workspace: its use list names the module the check copies"),
    ("tools/go.work.sum", "the tools workspace's hashes, copied beside its go.work for the worker image's legion-carry build"),
], lib=False)
