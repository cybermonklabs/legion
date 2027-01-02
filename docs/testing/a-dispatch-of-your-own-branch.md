# A running Dispatch, listener or broker of your own branch

To test a change against running servers, start a stack of your own from your checkout.
It needs no approval and no free slot.
Without `--binaries` (below), no committed or pushed branch is needed either: the stack runs the files that are in the checkout.

```text
packages/envoy/scripts/dev-stack-pod.sh up <name> [--minutes <n>] [--binaries <dir>]
packages/envoy/scripts/dev-stack-pod.sh list
packages/envoy/scripts/dev-stack-pod.sh down <name>
```

`up` builds Dispatch with its web app, the Envoy listener, the secrets broker, the sign-in issuer and NATS, and runs them with an empty Postgres in one pod.
So the same command tests a branch of the listener or of the broker.
With `--binaries`, it builds only the web app and takes the other programs from a directory (below).
It prints the addresses, the tokens and a sign-in address for a browser.
The addresses are on `127.0.0.1` of your machine, and no other machine can open them.
`up` needs `kubectl`, `bun` and `curl`, and `go` unless you give it `--binaries`.
Give the printed values to the test alone: exported in your own shell, `DISPATCH_URL` and `DISPATCH_TOKEN` point your own `dispatch` command at the stack.

The stack stops and is deleted 240 minutes after its start, or after the time that `--minutes` gives.
Run `down` when you finish earlier.

- A Playwright script opens the printed sign-in address first, then any page of the printed `DISPATCH_URL`.
  `localhost` is another host, which Dispatch refuses.

- A call of the API sends `DISPATCH_TOKEN` as its bearer token.

- After a change to the code, run `down` and then `up`: the second build takes only the time of what changed.
  With `--binaries`, after a change to Go code, build and unpack new programs first, as the section below says.

- When your pod was replaced, or an address stops answering, `up <name>` connects to the running stack again.
  Only its owner can use `up` and `down` on a stack: the owner is the name of your machine, so in a pod with a new name set `DEV_STACK_OWNER` to the owner that `list` prints.

- When a test needs a part that the stack does not have, start that part or its stand-in beside the stack, or add it to `packages/envoy/scripts/dev-stack.sh`.
  "No environment runs my feature" is no reason to stop or to wait for a deployment.

- `packages/envoy/scripts/dev-stack.sh` runs the same stack on your own machine, against a Postgres server that you have there.

The command makes its Job in the namespace that `DEV_STACK_NAMESPACE` names, on the cluster of the kubectl context `DEV_STACK_CONTEXT`.
A deployment of Legion can set both for its pods (`runtime.kubernetes.pod.env`).
Where they are not set, name a namespace in which you may create Jobs, run commands in pods and forward ports.

## A machine that cannot run `go build`

An agent pod refuses `go build`, so there `up` cannot build the stack's programs.
Push your checkout's commit, and build them at that commit in a build Job.
Run the following from the repository root.
If the runner needs `--owner` or `--project`, add them before `--sh` as described by `"$LEGION_REMOTE_TEST" --help`.

```bash
"$LEGION_REMOTE_TEST" --ref "$(git rev-parse HEAD)" --submit-once --artifacts /work/dev-stack-bin \
  --sh 'GOFLAGS=-ldflags=-w bash packages/envoy/scripts/dev-stack.sh --build-only /work/dev-stack-bin'
```

When the runner exits 0, set `archive` to the `gs://` address of `artifacts.tar.gz` in the `--artifacts: stored as` line.
Then download and unpack the archive and start the stack.
Replace `demo` with your stack's name.

```bash
account=$("$LEGION_REMOTE_TEST" --print-bucket-account) &&
  dir=$(mktemp -d) &&
  gcloud storage cp ${account:+--impersonate-service-account="$account"} \
    "${archive:?Set archive to the gs:// address printed by the runner}" "$dir/artifacts.tar.gz" &&
  tar -xzf "$dir/artifacts.tar.gz" -C "$dir" &&
  packages/envoy/scripts/dev-stack-pod.sh up demo --binaries "$dir/dev-stack-bin"
```

The stack then runs the Go programs of that commit, with the web app and the scripts of your checkout.
After a change to Go code, build and unpack new programs before `down` and `up`: `up` runs the ones in the directory that you give it.

`<dir>` must hold the programs as `dev-stack.sh --build-only <dir>` writes them.
When starting a new stack, `up` requires an executable `dispatch` in `<dir>` before it creates the Job.
It copies `<dir>` whole, following symbolic links, into the stack's pod, whose `dev-stack.sh` names each program that `<dir>` lacks.
