# pane-user-sudo.sh

- `pane-user-sudo.sh`

  a deployment whose panes run as a Unix user of their own keeps the daemon's keys from its agents:
  as root in a throwaway container it makes the daemon user, the pane user and its group, the sudo rule `visudo -c` accepts, a PostgreSQL cluster that asks the daemon's role for a password, and the daemon's keys as an operator writes them;
  then, as the daemon user, a daemon under `runtime.tmux.pane_user` with a tree's root claim and three worker claims:
  each stub runs as the pane user with that user's `HOME`, `USER` and `LOGNAME`, every read of a key of the daemon's and of `/proc/<daemon pid>/environ` is refused Permission denied, every file its own launch gave it is read, its shim's hello reached the worker stream socket, `legion claims stop` of the first ends it through the daemon's shutdown frame, the stop of the second, whose stub ignores SIGTERM and the end of its input, ends within the stop grace because its shim kills its process tree, which the shim says in its pane first and a pane that the daemon kills itself never shows, the stop of the third, whose stub ignores the same and whose shim hangs because Ctrl-S has stopped the terminal it writes to, takes the whole stop grace, after which the daemon's `kill-pane` has taken the pane by the time the stop returns, every process of it ends, and the shim never said that it stops its process tree, and once the tree is closed `ps -u <pane user>` lists nothing;
  last, the seven Go rows that need a real second user and a real sudo, each of which must print `--- PASS`: `TestRealTmuxAPaneUnderThePaneUser`, `TestRealTmuxPaneUserCutoverReplacesADaemonUserPane`, where a pane the daemon's own user started is read from the kernel to run as that user, stopped, and reported displaced once the deployment names the pane user, the same claim is then resumed as the pane user on the session its agent kept, which the daemon carries into the pane user's own sessions directory, and that pane is read as the pane user's and kept across a restart, `TestRealBootProbeThroughTheSudoRule`, `TestTheRealSwitchRoundTripsEachOpWithTheHost`, `TestTheRealSwitchEndsAHelperThatWillNotStop`, `TestTheRealSwitchReapsItsOwnSudoWhereTheEndFails`, where the end of a helper that stopped fails too and the daemon still continues, kills and reaps the sudo it started for that helper, and `TestTheRealSwitchEndsAWaitForAHeldClonesLockAtTheActsDeadline`, where the helper waits for the lock of a shared clone that another process holds only until the act's deadline.
  Throwaway container only

It mounts the checkout read-only: [`lib/pane-user-box.sh`](./lib/pane-user-box.md#libpane-user-boxsh) builds `legion` and runs the seven Go rows from a disposable checkout of the same HEAD and working files, so no mode, owner or git and jj file of the checkout changes, and [`lib/built-from.sh`](./lib/built-from.md#libbuilt-fromsh) still holds the binary to that source's revision and modified flag.
Each Go row is held to its own top-level `--- PASS` line ([`lib/go-tests-passed.sh`](./lib/go-tests-passed.md#libgo-tests-passedsh)), so a row that skipped or matched no test fails.

```sh
docker run --rm -v "$PWD:/legion:ro" -w /legion golang:1.27.3-trixie bash scripts/e2e/pane-user-sudo.sh
```
