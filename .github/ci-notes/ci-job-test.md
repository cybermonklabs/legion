# Notes for the test and tooling-checks jobs' steps

The derivations and the history of `.github/workflows/ci-job-test.yaml`, which points into this
file. Each `# why:` line of that workflow names the section below that holds the text that stood
there. A value's own arithmetic stays beside the value.

## End this runner when the group adds the probe line

The second step of the test job, after the checkout and before the setup, is the runner-loss probe: a merge group can lose a runner on purpose, for the live check of the replacement of a job that lost its runner (.github/ci-notes/ci-job-ci-ok.md#a-job-cancelled-from-outside-its-run-and-its-replacement-run).
Only a `merge_group` event runs it, with that event's base and head and no token: the step sets no `GH_TOKEN`, the checkout keeps no credential, and the script makes no API call.
The script, .github/scripts/ci-probe-end-runner.sh, reads .github/ci-probe from git at the head in the checkout, never from the working tree.
Only if the head holds the probe line does it fetch the event's base by its sha, `merge_group.base_sha`, and read the file there.
The fetch names that base exactly, rather than resting on the head having one parent.
It goes through .github/scripts/fetch-depth-if-shallow.sh, which in actions/checkout's shallow repository runs `git fetch --depth=1 --no-tags origin <sha>` and leaves a whole clone whole.
The fetch has a 60-second bound and prints its wall time in seconds on success.
A commit with no such path holds no lines.
Only a regular file holds lines: an entry of type blob and mode 100644 or 100755 in `git ls-tree`.
Any other entry at that path, a tree, a symlink (120000) or a gitlink (160000), holds no lines, and the script logs the entry's mode and type.
For such an entry `git show` prints a tree's listing or a symlink's target, and a line of either can equal the probe line.
The script counts lines on the blob's exact bytes, which it writes to a file, because a command substitution drops NUL bytes.
Its grep reads those bytes as text (`-a`), since in a file it takes for binary it may end a line at a NUL byte, and the probe line followed by a NUL byte would count.
So a line that holds a NUL byte, or any other extra byte, is not the probe line.
A grep that cannot count those bytes, any exit but 0 or 1, is a failed read: an empty count would compare as neither zero nor less than the base's, and the script would end the runner.
A failed fetch or read warns with the commit, its place in the group and the last words of git or grep, ends no runner and exits 0: a read fault cannot show that the group adds the line.
The script ends the listener only when the head holds more exact probe lines than the base, so a line already at the base, a line removed and a line in any other file end nothing.
The probe always uses the event's own base and head, so a prior group's probe line cannot kill a later group's runner.
It ends the runner as a shutdown of the machine does: SIGTERM to the one process whose comm is Runner.Listener, and with no such process, or more than one, it sends nothing, fails and names them.
Once it has sent the signal it never returns, but waits as `sleep infinity` until the runner cancels the step: a step that ends before the shutdown reaches the worker lets the worker start the next step, as F-q's capture shows (the header of .github/scripts/ci-probe-end-runner.sh), so every later step of the job is left undone.
The repository's file contains explanation only; a probe pull request adds the line.
A diff of that file alone selects `test`, and a replacement dispatch skips the probe.
