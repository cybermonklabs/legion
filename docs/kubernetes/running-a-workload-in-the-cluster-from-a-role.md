# Running a workload in the cluster from a role

A role sometimes needs something *running* rather than installed — a database for a test, a broker, a second copy of an application under test.
Its own pod holds a server only as the pod's test database (`runtime.kubernetes.test_postgres`) or as a test harness's own rootless install, at the pod's fixed reservation, which is how the Dispatch browser suite's Postgres runs today ([The tools a role's own work needs](the-tools-a-roles-own-work-needs.md#the-tools-a-roles-own-work-needs)); a server image, or more processors than the pod reserves, it cannot hold, and the worker image cannot carry a running server, so a role starts one in the cluster as a Job and reaches it by a Service name.
What makes that possible is the deployment's, not Legion's:
the ingress rule that admits connections from the namespace Legion's pods run in, the grant on Services and the admission rule that holds them, and the quota that counts them are declared in the deployment's own repository and applied by a person (dispatch://INFRA-206).
This section is what a role does where they exist.
Every rule below is that issue's and this issue's specification (dispatch://INFRA-71), each one stated as the condition the namespace's admission enforces;
a workload that breaks one is refused at submission with a message naming the rule it broke, so nothing here has to be taken on trust
— with the one exception this section marks where it arises, the reachability label, which admission does not check and whose absence is a workload that starts, costs its quota and answers nothing.

**A role has this only where its deployment gives it.**
Every Legion pod sets `automountServiceAccountToken: false` (`AutomountServiceAccountToken`, `internal/runtime/sandbox/manifest.go`), so a role holds a Kubernetes credential only where its operator projects one through `runtime.kubernetes.pod.volumes` ([Configuration](configuration.md#configuration));
the image carries the client and no credential for it ([Worker image](worker-image.md#worker-image)).
Three answers tell a role which deployment it is in, and they are the gate for everything below:

```sh
kubectl -n <namespace> auth can-i create jobs      # may this role start a workload at all
kubectl -n <namespace> auth can-i create services  # may it give one a name on the network
kubectl -n <namespace> auth can-i get services     # `kubectl apply` reads the live object before it creates one
```

The third is not a duplicate of the second.
The sequence writes its Service with `kubectl apply`, which is client-side by default and reads the object it is about to create before it creates it, so a role that may create a Service but not read one gets `Error from server (Forbidden): error
when retrieving current configuration of: … cannot get resource "services"` and never reaches the create.
Both verbs are needed for the sequence as written, which is why the gate asks for both.
A deployment that granted the create without the read would still admit a `kubectl create` of the same file;
this section publishes no second form for that case, and no deployment answering that way has been measured
— in this one, before dispatch://INFRA-206's declarations were applied, both Service answers were `no`.

None of the three is the answer a role with no credential gets.
The image ships no kubeconfig and sets no `KUBECONFIG`, so without a projected token `kubectl` builds no in-cluster configuration at all:
it falls back to `localhost:8080` and **exits 1**, its last line `The
connection to the server localhost:8080 was refused - did you specify the right host or port?` (measured from a role container with the in-cluster environment removed).
That is as conclusive as `no` — nothing in this section applies, and a tool the work needs on the issue's own files arrives the way it already does, below.
A `yes` to the first and a `no` to either of the others is a deployment where the sequence as written does not run:
a workload can be started there, and the sequence cannot give it a name to be reached by.

**Unless all three commands answer a bare `yes`, submit nothing.**
The sequence submits its Job before its Service, and the Service step is refused `Forbidden` wherever either Service answer is `no`, so a refusal there finds a Job already submitted, and the sequence's own trap deletes it.
Measured on 2026-10-25 with a Service step the namespace's admission refused
— a refusal of another kind that ends the step the same way, with `kubectl apply` failing
— the trap deleted the Job within six seconds of its submission, while its pod was still `Pending`, and nothing of it was left.
A role whose shell went away before the trap ran removes it with the recovery line under the sequence.

`<namespace>` is the namespace the workload runs in, and each command names it because a pod's `kubectl` has no kubeconfig and takes its default namespace from the pod instead:
`POD_NAMESPACE` when that is set, else the `namespace` file the projected credential carries (`/var/run/secrets/kubernetes.io/serviceaccount/namespace`), else `default`.
Without `-n`, the gate answers for whatever namespace the pod's projection names, which a role cannot see from this page and cannot assume is the workload's.
In a pod projected as this deployment projects one, that file names the workload's namespace, so the form without `-n` answers as `-n <namespace>` does, which is why it reads as working;
the same account asked with `-n` the namespace Legion's own pods run in answers `no` to all three (measured from a role container on 2026-10-25).
The sequence below passes no `-n` and runs in that default namespace, so the gate's answers hold for it only where the default is `<namespace>`.

The sequence has two sources for its namespace, and they agree only where `POD_NAMESPACE` does not say otherwise.
Its `kubectl` commands, the recovery line's included, take that default, `POD_NAMESPACE` first;
its reachability address is built from the `namespace` file alone.
Where a pod set `POD_NAMESPACE` to another namespace, the Job and its Service would be made in one and the check would dial a name in the other, with no Service behind it.
That gap is latent, recorded here rather than closed:
Legion's runtime sets no `POD_NAMESPACE` (nothing in `packages/daemon` names it), an operator's `runtime.kubernetes.pod.env` could, and it was unset in the role container the runs of 2026-10-25 below came from.

The rules the workload must satisfy.
Every one but the last is enforced by the namespace's admission rather than by anyone's good behaviour;
the last is enforced by nothing, which is why it is marked where it stands:

- it runs under gVisor (`runtimeClassName: gvisor`) on the compute class the deployment's declaration names, selected by `nodeSelector`;
  that class creates a machine rather than falling back to a general one, so a small workload waits about eighty seconds to start;

- its largest container requests at least four processors — a smaller job belongs in the role's own pod;

- it bounds itself **twice**: `activeDeadlineSeconds` on the Job *and* on its pod template, each at most twelve hours, with `ttlSecondsAfterFinished` on the Job at most twenty-four, so the Job and its pod go on their own and nobody may orphan one.
  Each of the three is a refusal of its own: a manifest that sets the deadline on the template alone is refused as plainly as one that sets neither;

- it carries no identity: `automountServiceAccountToken: false`, and no service account of its own;

- it mounts only an empty directory, the downward API, or an ephemeral filesystem volume of the scratch storage class the deployment's declaration names, whose claim template carries no labels, annotations, data source, volume or selector.
  **No disk outlives the workload**, which is what a database a test fills and discards needs;

- it carries the pod label the deployment's declaration names for a workload that asks to be reachable.
  **This is the one rule admission does not enforce**:
  a workload without that label is admitted, started, charged against the shared quota, and reachable by nothing, because the ingress rule selects the label rather than the namespace.
  Nothing refuses it and nothing says so; the symptom is the reachability check below ending at its deadline with `TimeoutError` every try — a timeout, not a refusal.
  A refusal is a workload the packets do reach:
  still starting in the first seconds, nothing listening on the port if it lasts the whole wait, as the readings under the sequence set out.
  It is why the check is the step after the wait rather than the last.
  A role that sees it compares the labels on **the workload's** pod, which the sequence's trap prints before it deletes anything (`--show-labels`;
  a pod of this namespace — a role may not read its own, in the namespace Legion's pods run in), with the deployment's declaration
  — not the Service's endpoints, which this identity may not read (`kubectl auth
  can-i get endpoints` answers `no`).
  The label's name is in that declaration, with the compute class, the storage class and the namespace; a role reads it there rather than here.

Name the workload for the issue **and for the run**, as everything else on this cluster is named for what owns it (`issue-legion-<project>-<issue key lowercased>`, `legion-<project>-<issue key lowercased>` above).
The issue is the name's prefix, `<issue key lowercased>-<what it is>-`, which the Job's manifest carries as `metadata.generateName`;
the run is the API server's part, five random characters it appends at each create, answering with the whole name
— for instance `infra-71-postgres-` followed by five such characters — which the sequence reads from that answer and writes into its Service.
The issue key carries its project, so the name cannot collide with another project's.
The rest is the server's for a reason: a name a role picks itself can be one that something else in the namespace already holds or will declare, and a Service takes its Job's name, so the Job's name is taken among the Services too, and the first anyone knows of it is another stack's apply failing `AlreadyExists`.
A name the API server generates is not one any declaration chose: it exists from the create that made it.
`kubectl apply` refuses `generateName` before it sends anything (`error: from <prefix>: cannot use generate name with apply`), which is why the sequence creates its Job with `kubectl create` and applies only its Service.

A name a role reuses is a name something else is using, as was measured here before the server named the run.
A bare `postgres`, or even `infra-71-postgres`, is shared by every role of one issue under one identity, and every step after the Job's acts on whatever holds that name:
both waits select its pod, the reachability check reaches its database, and the trap's `kubectl delete job` takes it and its Service away mid-test.
And a role that re-ran the sequence after any failure met a worse version of the same thing, because a pod keeps its `job-name` label while it terminates:
measured here, the second run's `--for=create` returned 0 in **1 s on the previous run's dying pod**, and the Ready wait reported `condition met` for one pod and `NotFound` for the other while the workload that would actually serve was still `Pending`.
A reader who took that Ready at its word would run the reachability check against a workload that is not up and be sent, by the bullet above, to the one failure this section says announces nothing.
A suffix new at each create, which the server makes, is what removes the whole class: the selector cannot match a corpse that never carried it.

The Job's manifest is the first of the two the sequence below writes, under the name the API server gives it.
The name on the network is the second, a Service, held to a cluster-internal address: no node port, no load balancer, no external address and no external name.
It is admitted only while the Job it fronts owns it, so removing the Job removes it too and leaves nothing for a person to sweep
— which is why its `ownerReferences` carries the Job's own uid, read from the create's own answer.
It selects its pods by that same uid and by nothing else:
the namespace's admission requires a Service's selector to be exactly `batch.kubernetes.io/controller-uid` at the uid of the Job that owns it, because a rule checking a submission sees only the object submitted and cannot look a Job up, so a selector by name would let a Service owned by one Job front another's pods.
A `job-name` selector, though the Job puts that label on its pods too, is refused at submission, naming that rule.

The whole sequence, from a role holding nothing but its checkout and that credential.
It writes both manifests outside the checkout, into a directory `mktemp` makes under `$TMPDIR` (or `/tmp`), never the issue's workspace:
the workspace is a jj working copy of this public repository, so a manifest left there is snapshotted into the role's working-copy commit and the password in it can reach the branch.
It runs as a `bash` of its own, from a file, and detached from the command that starts it, because its clean-up is a trap and a role's bash tool ends a command that runs past its timeout by killing that command and every process under it, too fast for any trap to run (below).
Detached, the sequence is outside what the tool kills; the last line holds the call until the sequence has ended and then prints what it printed.
The five lines in angle brackets are the only ones a role fills in: the issue key, the owner, the project, and the two lines it reads from the deployment's declaration.
The owner is the login of the person who answers for the run, and it has no default.
The project is the key of the project the run is for; leave `project` empty to take `LEGION_PROJECT` from the role's environment instead.
The sequence writes both as the labels `owner` and `project` on the Job and on its pod template, and it stops before it creates anything when either is missing or breaks the rule of a label value: a lower-case letter first, a lower-case letter or a digit last, and only lower-case letters, digits, `_` and `-` between, at most 63 characters.

```sh
sequence=$(mktemp "${TMPDIR:-/tmp}/sequence.XXXXXX")              # not the checkout: see above
cat > "$sequence" <<'SEQUENCE'
set -euo pipefail
owner=<the login of the person who answers for the run>
project=<the key of the project the run is for, or empty to take LEGION_PROJECT>
project=${project:-${LEGION_PROJECT:-}}
label_shape='^[a-z]([a-z0-9_-]{0,61}[a-z0-9])?$'
label_rule="a lower-case letter first, a lower-case letter or a digit last, and only lower-case letters, digits, _ and - between, at most 63 characters"
[[ $owner =~ $label_shape ]] || { echo "sequence: the owner '$owner' breaks the rule of a label value: $label_rule" >&2; exit 2; }
[[ $project =~ $label_shape ]] || { echo "sequence: the project '$project' (else LEGION_PROJECT) is missing or breaks the rule of a label value: $label_rule" >&2; exit 2; }
echo "sequence: process $$; a deliberate stop is: kill -TERM -- -$$"
workload=""                                    # the Job's create sets it; the trap reads it
run=$(python3 -c 'import secrets; print(secrets.token_hex(4))')
echo "run: sequence-run=$run"                  # the Job's label, which exists before its name
dir=$(mktemp -d "${TMPDIR:-/tmp}/workload.XXXXXX")
password=$(python3 -c 'import secrets; print(secrets.token_hex(16))')

cleanup() {
  status=$?
  trap - EXIT INT TERM HUP
  trap '' INT TERM HUP                         # this shell ignores any further stop
  # Each kubectl below runs under setsid -w, in a session of its own, out of the stopped group:
  # kubectl dies of a SIGTERM it inherited ignored, and its waits catch SIGINT and SIGHUP too.
  set +e
  if [ -z "$workload" ]; then                  # no name read: find this run's Job by its label
    echo "cleanup: no Job name was read; deleting by label sequence-run=$run"
    setsid -w kubectl delete job -l sequence-run="$run" --cascade=foreground --ignore-not-found \
      || { echo "cleanup: the Job's delete failed"; [ "$status" -ne 0 ] || status=1; }
    setsid -w kubectl get jobs -l sequence-run="$run"   # empty is no proof none is left: see below
    rm -rf "$dir"
    echo "sequence: exit $status"
    exit "$status"
  fi
  if [ "$status" -ne 0 ]; then                 # what the readings below send a role to look at
    setsid -w kubectl get pods -l job-name="$workload" --show-labels
    setsid -w kubectl logs -l job-name="$workload" --tail=20
    setsid -w kubectl get pods -l job-name="$workload" \
      -o jsonpath='{range .items[*].status.containerStatuses[*]}{.name}: {.state}{"\n"}{end}'
    setsid -w kubectl get service "$workload" --ignore-not-found \
      -o jsonpath='{range .spec.ports[*]}port {.port} -> targetPort {.targetPort}{"\n"}{end}'
  fi
  setsid -w kubectl delete job "$workload" --cascade=foreground --ignore-not-found \
    || { echo "cleanup: the Job's delete failed"; [ "$status" -ne 0 ] || status=1; }
  setsid -w kubectl wait --for=delete service/"$workload" --timeout=60s \
    || { echo "cleanup: the Service is still there"; [ "$status" -ne 0 ] || status=1; }
  setsid -w kubectl get job,service "$workload" --ignore-not-found   # nothing once both are gone
  setsid -w kubectl get pods -l job-name="$workload"                 # "No resources found"
  rm -rf "$dir"
  echo "sequence: exit $status"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
trap 'exit 129' HUP

cat > "$dir/job.yaml" <<YAML
apiVersion: batch/v1
kind: Job
metadata:
  generateName: <issue key lowercased>-postgres-   # the API server adds five characters
  labels:
    sequence-run: "$run"                # on the Job alone, not its pods: how the trap finds it unnamed
    owner: "$owner"                     # on the Job and on its pod template
    project: "$project"
spec:
  activeDeadlineSeconds: 3600           # on the Job, at most 43200
  ttlSecondsAfterFinished: 3600         # at most 86400
  backoffLimit: 0
  template:
    metadata:
      labels:
        owner: "$owner"
        project: "$project"
        <the pod label the deployment's declaration names for a workload that asks to be reachable>
    spec:
      restartPolicy: Never
      activeDeadlineSeconds: 3600         # on the pod template, at most 43200
      automountServiceAccountToken: false
      runtimeClassName: gvisor
      nodeSelector:
        <the compute-class selector the deployment's declaration names>
      containers:
        - name: db
          image: mirror.gcr.io/library/postgres@sha256:979bccfde35445db618c65107d27d08c6c21339d8dc3ad4c830c6633947be0e4   # Google's mirror: the cluster pulls this image itself, and this example is outside CI's reach
          terminationMessagePolicy: FallbackToLogsOnError   # an exited server's last lines stay in its status
          env:
            - { name: POSTGRES_PASSWORD, value: "$password" }
          resources:
            requests: { cpu: "4", memory: 8Gi }      # the largest container asks at least 4 CPU
          volumeMounts:
            - { name: data, mountPath: /var/lib/postgresql }
            - { name: shm, mountPath: /dev/shm }   # the server's dynamic shared memory; a pod's own /dev/shm is 64 MiB
      volumes:
        - name: data
          emptyDir: {}                    # dies with the pod, by design
        - name: shm
          emptyDir: { medium: Memory, sizeLimit: 1Gi }   # as CI's Postgres services have (docs/testing/containers-a-test-starts.md)
YAML
created=$(kubectl create -o jsonpath='{.metadata.name} {.metadata.uid}' -f "$dir/job.yaml")
workload=${created% *} uid=${created#* }       # the name it was given, and what the Service must name
echo "workload: $workload"                     # the name the recovery line below needs

cat > "$dir/service.yaml" <<YAML
apiVersion: v1
kind: Service
metadata:
  name: $workload
  ownerReferences:
    - { apiVersion: batch/v1, kind: Job, name: $workload, uid: $uid }
spec:
  type: ClusterIP                         # the only kind this namespace admits
  selector: { batch.kubernetes.io/controller-uid: $uid }   # its owner's pods, no one else's
  ports: [{ port: 5432, targetPort: 5432 }]
YAML
kubectl apply -f "$dir/service.yaml"

kubectl wait --for=create pod -l job-name="$workload" --timeout=120s   # it does not exist yet
kubectl wait --for=condition=Ready pod -l job-name="$workload" --timeout=300s
ns=$(cat /var/run/secrets/kubernetes.io/serviceaccount/namespace)
address="$workload.$ns.svc.cluster.local"
python3 - "$address" 5432 <<'PY'                                  # does it answer yet?
import socket, sys, time
host, port = sys.argv[1], int(sys.argv[2])
readings = {
    "ConnectionRefusedError": "reachable, and nothing listens on that port: read the pod's status, log and ports printed below",
    "TimeoutError": "packets dropped: compare the pod's labels printed below with the reachability label",
    "gaierror": "the name does not resolve: no Service of that name in the namespace the address names",
}
deadline = time.monotonic() + 60
while True:
    try:
        with socket.create_connection((host, port), timeout=5):
            print("answered")
            break
    except OSError as error:
        if time.monotonic() >= deadline:
            kind = type(error).__name__
            print(f"never answered: {kind}: {error}")
            print(f"reading: {readings.get(kind, 'not one this section reads')}")
            sys.exit(1)
        time.sleep(2)
PY
kubectl logs -l job-name="$workload" --tail=5                    # and what it says it is doing

# The work itself goes here, inside this script: "$address" port 5432, user postgres, password
# "$password". The trap above tries to remove the workload on every exit it runs on, and prints
# `sequence: exit <status>` last. It can leave the workload: on a SIGKILL or the role's pod going
# away, or on another signal the trap neither catches nor ignores, which can end the sequence or
# its trap part-way with no `sequence: exit` line; on a clean-up step that fails, which it prints;
# and on a create the API server stores after its label delete has listed the Jobs (see below).
SEQUENCE
echo "sequence: $sequence, its output in $sequence.log"
flock "$sequence" setsid -f bash "$sequence" > "$sequence.log" 2>&1 < /dev/null   # out of the tool's reach
flock "$sequence" cat "$sequence.log"          # waits for the sequence to end, then prints its output
```

On every exit of that `bash` — the work's end, a failed step, or `SIGINT`, `SIGTERM` or `SIGHUP` — the trap runs.
When the status is not 0 it first prints what the readings below send a role to look at:
the workload pod's line with its labels, the last twenty lines of its log, its container's state, and the Service's port and target port.
The state is there because a log read from a pod whose server has exited can fail
— the read goes to the machine the pod ran on, and on 2026-10-25 it timed out in two of eight runs of a server that had stopped
— while the state comes from the cluster's own record, and `FallbackToLogsOnError` in the Job puts the last lines of the server's log into it when the server exits with an error.
Then the trap deletes the Job with `--cascade=foreground`, which returns once the Job's pod is gone, since the Job controller's owner reference on the pod holds the Job's deletion back (6 s for a running `postgres:16`, 31 s for one still initialising, measured 2026-10-25);
waits for the Service, whose owner reference, written without `blockOwnerDeletion`, holds nothing back, so the foreground delete does not wait for it;
lists the Job, the Service and the pods by this run's name, which prints nothing and `No resources
found`; and exits with the status it began with, or 1 when a clean-up step failed after a run that had succeeded, printing it last as `sequence: exit <status>`, since the call that waits for a detached sequence prints its output and not its status.
A trap that runs before the sequence has read its Job's name from the create's answer
— the create refused, or a stop that landed first — looks for the Job by this run's label instead.
The sequence draws eight random hexadecimal characters before the create, prints them as `run: sequence-run=<value>`, and writes them as a label on the Job's own metadata, not its pod template, so the label is never one a pod carries and cannot be read as the reachability label.
That trap prints `cleanup: no Job name was read; deleting
by label sequence-run=<value>`, deletes every Job the server lists with that label, with `--cascade=foreground`, lists the Jobs carrying it, and exits with its status.
After a refused create, or a stop before the create's request left, there is no Job, and the delete finds nothing.
Otherwise the delete finds the Job only if the API server has stored it by the time the delete lists the Jobs.
In every run measured on 2026-10-25 for dispatch://INFRA-232 whose label delete found a Job
— the stop placed between the create's answer and the line that reads it, and two of the twenty-six stops in the bullet below, sent 0.33 s and 0.35 s after the first line (that issue's tester measured two more, at 0.318 s and 0.320 s, sjawhar/legion#2195)
— the delete removed it, and none of the twenty-six left a Job.
Nothing the 0.33 s and 0.35 s runs printed shows whether their stop landed while the create was in flight or after its answer.
A create the server finishes only after that listing
— its request still in flight when a stop or a failed connection ended `kubectl create` — leaves a Job the delete never saw.
No run measured that case, and none rules it out.
The trap's own listing shows such a Job only if the server stored it before that listing, and prints `No resources found` if later, so an empty listing there does not show that no such Job exists;
the block's closing comment names this case among those the trap can miss.
Such a Job would run until the 3600 s deadline it and its pod carry, holding the four processors it requested.
So after every run whose trap printed `cleanup: no Job name was read`, list `kubectl get jobs -l sequence-run=<the printed value>` once more after the sequence has ended, and remove any Job it lists with `kubectl delete job -l sequence-run=<the printed value> --cascade=foreground`, the recovery that removed a Job a `SIGKILL` left before its name was printed, measured on 2026-10-25.
No wait was measured either: how long after its client is gone the server can still store a create is not known, so an empty listing shows only that no such Job was stored by the time the listing ran.
Another run's Job carries a value drawn for that run, so neither command touches it.
No Service exists on that path: the sequence applies its Service only once it has read the name.

**A timeout of the role's own bash tool is what the detaching is for.**
The tool ends a call that runs past its timeout by signalling the command and every process under it and killing them almost at once:
on 2026-10-25 a probe logging every 20 ms after a `SIGTERM` logged for 70 ms in one run and not at all in two others, and the sequence as this page published it before it detached, run in a call's foreground with a 40 s timeout, was gone with its Job, its Service and its running pod left behind, in two runs.
That is the `SIGKILL` case below, and nothing in the call's output says so.
A process in a session of its own is still killed while it descends from the call (`setsid --wait` was, measured the same day);
`setsid -f` hands it to the system's init, which is what takes it out of the tool's reach.
Run as published here, with the same 40 s timeout, the call ended at its timeout and the sequence ran on, answered, ran its trap and left nothing.
A call that timed out has printed the sequence's file and its log before anything else, so a later call re-attaches with `flock <the sequence's file> cat <its log>`, which waits for the sequence to end and prints everything it printed;
`cat` of the log alone shows how far it has got.

A stop signal sent to the sequence's process group
— `kill -TERM -- -<process>`, which its first line prints, is the deliberate stop
— runs the trap at once; one sent to its `bash` alone runs it only when the step in progress returns, which each step's own timeout bounds.
Measured on 2026-10-25: that `kill -TERM` during the work ran the trap and the sequence exited 143 with nothing left;
`SIGHUP` and `SIGINT` sent to the group during the Ready wait, and `SIGINT` and `SIGTERM` sent to it during the check, each ran the trap within a second;
`SIGTERM` sent to the `bash` alone during the Ready wait ran it 76 s later, when the wait returned, and `SIGINT` sent to it alone during a check that was being refused ran it 58 s later, when the check gave up.
Once the trap runs, its shell ignores further `SIGINT`, `SIGTERM` and `SIGHUP`, and it runs each of its `kubectl` commands under `setsid -w`, in a session of its own, so a stop sent to the sequence's group while the trap runs
— a second stop, or one sent after a failed step or the work's end started the trap
— reaches neither the shell nor its `kubectl`, and the clean-up runs to its end.
The sessions are needed because `kubectl`, a Go program, dies of a `SIGTERM` it inherited ignored, and while it waits it catches `SIGINT` and `SIGHUP` too:
on 2026-10-25, `kubectl wait --for=delete` started with all three ignored, against an API server whose watch never answered, ended on each of them, and kubectl's source shows its `delete` waiting through the same code.
Of the stop signals, only a `SIGKILL` ends a clean-up in progress, and it ends the shell alone:
the `kubectl` then running finishes in its own session, and `flock … cat` waits for it.
A signal the trap neither catches nor ignores can end the clean-up too.
Measured on 2026-10-25 on this block, filled in, with one fixture line for the work, each stop sent to the group:
`SIGTERM` once it had answered and then a second `SIGTERM` 0.5 s later, a `SIGINT` 0.3 s later or a `SIGHUP` 0.3 s later, each printed `sequence: exit 143` and left nothing;
with failing work, one `SIGINT` or one `SIGTERM` sent as the trap began its readings printed `sequence: exit 1` and left nothing.
The block without these lines failed those runs:
a `SIGTERM` during the readings ended the trap there, and with the ignore but no sessions a second `SIGTERM` killed the trap's `kubectl delete` (it printed `cleanup: the Job's
delete failed`); each left the Job, its Service and its pod.
A `SIGKILL` before the trap runs, or the role's pod going away, ends the sequence with no trap and no `sequence: exit` line:
a `kill -KILL -- -<process>` once it had answered left the Job, its Service and its pod, and the two lines below removed them in 1 s.
The Job's two deadlines bound what such a run leaves, and a role that stopped that way
— or that ran the sequence in its tool's foreground and saw the call time out — removes it with the name the sequence printed once its Job was created:

```sh
kubectl delete job <the printed workload name> --cascade=foreground
kubectl wait --for=delete service/<the printed workload name> --timeout=60s
```

A role that lost the name lists the Jobs with `kubectl get jobs`.
Its issue's start with its issue key, and so do its sibling roles', so it deletes only the one it started.
A run can leave a Job with no name printed:
a `SIGKILL` or the role's pod going away before the name printed;
a label delete that failed, printing `cleanup: the Job's delete failed`;
and a stop or failed connection whose create the server stored only after the trap's label delete had listed the Jobs (above).
Each printed its label first, and `kubectl delete job -l sequence-run=<the printed value> --cascade=foreground` removes that Job once the server has stored it, as it removed the one a `SIGKILL` left on 2026-10-25; it had no Service yet.

That check is `python3`, which the image carries, because **the role container had no client for any of these servers** when it was written ([Worker image](worker-image.md#worker-image)), a role may not `exec` into the workload's pod, and installing one in its own pod is the withheld `operator-setup` capability.
The first of those three reasons has since changed, and only the first:
the image this repository builds carries `psql`, `redis-cli`, `sqlite3`, `nc` and `dig` from dispatch://INFRA-221's merge on 2026-10-25 onward, and a role has them once its deployment pins a digest built from that merge or a later commit of `main` ([Pin by digest, never by tag](pin-by-digest-never-by-tag.md#pin-by-digest-never-by-tag))
— a role on an older digest still has none of them, and `python3` runs on both.
The role container the runs of 2026-10-25 below came from was one of those: `command -v psql redis-cli sqlite3 nc dig` found none of the five.
What the check proves is what a role needs first, that the address resolves and the port answers, and when it does not, it names the class of the failure, which is what the readings below key on.

It loops because `kubectl wait` cannot tell a role the server is listening.
The pod carries no readiness probe, so `condition=Ready` means the container started, and a database spends its first seconds initialising with its listener closed
— `postgres:18`'s entrypoint does exactly that.
A connection *refused* in those first seconds is the workload reachable and not listening yet: the loop retries and it answers.
When the minute runs out, the check prints the class of its last attempt alone, with a reading for it, and each reading is the next thing to check rather than a proof:

- `ConnectionRefusedError` — the packets reach the workload and nothing listens on the port its Service sends them to.
  The pod's line, which the trap prints with the rest before it deletes anything, says which way to look.
  `Running` is a server listening somewhere other than the Service's `port -> targetPort`, or one still starting a minute after Ready, and its log tells the two apart;
  any other status is a server that stopped, whose reason is in its log or, when the log cannot be read, in its container's state.
  The cluster refuses rather than drops in both cases, whether the pod runs with nothing on that port or has already exited.
  A server that stops by itself shows here and not at the Ready wait:
  a `postgres:16` given an invalid setting ran its initialisation, was Ready long enough for the wait to return and exited about a second later, and a container that exited the moment it started was reported Ready all the same, so in both the check was refused every try.

- `TimeoutError` — the packets are dropped rather than refused, which is what the missing reachability label above produces:
  compare the pod's labels, which the trap prints, with the deployment's declaration first.

- `gaierror` — the name does not resolve:
  there is no Service of that name in the namespace the address names, because the address was mistyped or because of the namespace gap above.
  The sequence stops at a refused Service step before it reaches the check, so a refusal there never shows as this.

Speaking the protocol is a client library onto the issue's own disk, the way every other tool that works from the checkout arrives (below), run from the checkout against that same address, or, on a digest that carries them, one of the image's five clients
— never a binary a role installs into its pod itself.
The trap's listing asks for the Service by name as well as the Job and its pod, because the grant that admits a Service also lets this identity get, list and watch one, so the listing is what shows the Service went with its Job.
The Service's endpoints are still out of reach (`kubectl auth can-i get endpoints` answers `no`, and so does the same question of `endpointslices`), which is why the bullet above compares the workload pod's labels rather than the Service's endpoints.

**What of this has been run, where, and when.**
This section is written from commands executed in the deployment it describes, and that deployment's grants change under it:
the apply of dispatch://INFRA-206's declarations on 2026-10-25 turned two of the gate's three answers from `no` to `yes`.
So each bullet below carries the date of the run behind it, and a reader runs the three gate commands itself rather than trusting the answers recorded here:

- *Executed from a role container on 2026-10-25, for dispatch://INFRA-232, with the sequence as this page published it then, through the role's own bash tool* (dispatch://INFRA-386 has since added the trap's ignore line, put `setsid -w` in front of the trap's `kubectl` commands and changed comments in the block):
  the block taken from this page with only its three bracketed lines filled in, each run under the name the API server gave it and a run label of its own, and a fixture changing one line of it where named.
  As published, with reads of the workload pod's labels and of the Jobs carrying the run label added:
  `run: sequence-run=` and eight characters printed first, `workload: infra-232-postgres-` and five characters printed after the create, the Job admitted with its run label and listed by it, the pod carrying its Job's `batch.kubernetes.io/controller-uid` at the uid the create returned and not the run label, the Service created under the Job's name, `answered`, the trap's listing empty, `sequence: exit 0` about 90 s after the start, and no Job of that name left.
  While that run was under way, a second run stopped by a `kill -TERM -- -$$` placed right after the create, before the line that reads its answer:
  the trap printed `cleanup: no Job name was read; deleting
  by label sequence-run=<value>`, deleted that run's Job, listed none and ended `sequence: exit 143`, while the first run's Job stayed `Running` beside it and went on to `sequence: exit 0`.
  The same stop on the block as it stood before the label printed `cleanup: no Job name was read; nothing removed` and left its Job running until a delete by name removed it.
  Twenty-six more runs, each sent `kill -TERM -- -<process>` between 0.10 s and 0.45 s after its first line while the first run was still under way:
  the earliest, before the trap was installed, printed nothing and made nothing;
  of those that took the label path, two found the Job the create had made and deleted it by the label, and the rest found nothing;
  the later ones had read the name and deleted their Job by it.
  Each of the others ended `sequence: exit 143`, and no Job of theirs was left.
  For the two that found a Job, nothing they printed shows whether the stop landed while the create was in flight or after its answer;
  for the rest, whether it landed before the create's request left or while it was in flight.
  A `kill -KILL -- -<process>` that landed before the name printed left a Job with no name printed, and `kubectl delete job -l sequence-run=<the printed value> --cascade=foreground` removed it in 31 s, its pod still initialising.

- With the Job's `cpu` request `"1"`: the create refused by admission naming the four-processor rule, under a name the server had already generated, the trap deleting by the run label and finding nothing, `sequence: exit 1`, and no Job left;
  that fixture with the trap's no-name branch taken out, run before the label was added, printed `error: resource name may not be empty` and `cleanup: the Job's delete failed`, then `cleanup: the Service is still there`, for objects that never existed.
  With the Service selecting by `job-name`:
  refused by admission at the apply, naming its rule, and the generated Job deleted while its pod was `ContainerCreating`, nothing left.
  With a 120 s stand-in for the work and a call timeout of 30 s:
  the call ended at its timeout, the log showed `answered`, and `kill -KILL -- -<process>` then left the Job, its Service and its running pod and printed no `sequence: exit` line;
  the two recovery lines, given the printed name, removed them in 1 s.
  And the two facts the naming paragraphs rest on, run before the label was added:
  `kubectl apply` of the Job's manifest, run in the block in place of the create, refused it before sending anything, `error: from infra-232-postgres-: cannot use generate name with apply`, and the trap removed nothing;
  and `kubectl create --dry-run=server` admitted a Job with a generated name, a Job whose name the client chose, and one setting both a name and a one-letter `generateName` under the client's name
  — on that date the namespace's admission did not require a generated name, which dispatch://INFRA-383 adds.

- *Executed from a role container on 2026-10-25, for dispatch://INFRA-215, with the sequence as published then (before dispatch://INFRA-232 moved the Job to a generated name), through the role's own bash tool*:
  the block taken from this page with only its three bracketed lines filled in and pasted into a tool call, each run under its own suffix, and a fixture changing one line of it where named.
  As published: `answered`, the trap's listing empty, `sequence: exit 0`, the call returning 92 s after it started.
  With the Service's `targetPort` changed:
  `never answered: ConnectionRefusedError` and its reading after the minute, the pod `Running` and `port 5432 -> targetPort 5433` printed, `sequence: exit 1`.
  With `postgres:16` given an invalid setting: refused every try, the pod `Error`, its log and its container's state both carrying the server's `FATAL` line.
  With the reachability label's line removed: `TimeoutError` after the minute.
  With the address renamed: `gaierror`.
  With a call timeout of 40 s and of 20 s (the second with a 90 s stand-in for the work):
  the call ended at its timeout, the sequence ran on to `sequence: exit 0` with nothing left, and a later call's `flock … cat …` waited for the end and printed the whole run.
  `kill -TERM -- -<process>` during the work: the trap ran, `sequence: exit 143`, nothing left.
  `kill -KILL -- -<process>` during the work: the Job, its Service and its pod left, and the two recovery lines removed them in 2 s.
  And, run the same way, the sequence as this page published it until then, in the call's foreground with a 40 s timeout:
  the call ended at its timeout and the Job, its Service and its running pod were left, until the recovery lines removed them.
  None of this issue's Jobs was left after the runs.

- *Executed from a role container on 2026-10-25, for dispatch://INFRA-215, with the sequence run in the foreground of a process of its own, before it detached*:
  the steps from the Job to the trap were as published then.
  The three gate commands answering `yes`, and `get endpoints`, `get endpointslices` and `patch jobs` answering `no`;
  `POD_NAMESPACE` unset, and none of `psql`, `redis-cli`, `sqlite3`, `nc` and `dig` on the `PATH`.
  Ready 79 s after the submission on a cold machine, `answered` 2 s later, the trap's foreground delete in 6 s and the Service wait at once.
  The `targetPort`, invalid-setting, label and address fixtures as above, and a container that exits the moment it starts, reported Ready and then refused every try.
  With the Service selecting by `job-name`: refused by admission at the apply, naming its rule, and the Job deleted while its pod was `Pending`.
  The other signals the paragraph on stopping sets out, with what it records of each, and a `SIGKILL` to the `bash` during the Ready wait, which left the Job for the two recovery lines to remove in 2 s.
  The namespace's quota for Jobs counted 4 processors per workload and was back at 0 after them.
  Once, with fourteen sequences submitted within four seconds, a Service step failed `Error from server (Conflict)` on the namespace's quota object, which another submission had just changed;
  the trap removed that run's Job, and a re-run went through.
  And the credential-less gate again, with the in-cluster environment removed: exit 1, `The connection to
  the server localhost:8080 was refused …`.

- *Executed from a role container on 2026-10-25, for dispatch://INFRA-234*:
  the three gate commands, **all three answering `yes`**, and the grant matrix behind them (`create`/`delete`/`get`/`list`/`watch jobs`, `get`/`list pods`, `get pods/log`, `delete pods` and `create`/`get`/`list`/`watch`/`delete services` `yes`;
  `patch`/`update jobs`, `create pods` and `get`/`list` of `endpoints` and of `endpointslices` `no`);
  and **the whole sequence for real**, as published then under a fresh suffix
  — the Job applied and created, its uid read, the Service applied exactly as published then and created, the pod waited for into existence (at once) and then to Ready (70 s), the workload pod's labels read and carrying both its Job's `batch.kubernetes.io/controller-uid` and the reachability label, the reachability check answering by the Service name about two seconds after the Ready wait returned
  — the same block with one print per attempt added saw its first connection refused and the retry answer, the listener opening a second or so after Ready, which is the starting-up case the paragraph under the sequence describes
  — the Job's log ending `database system is ready to accept connections`, `kubectl delete job` run, and the closing listing showing the Job and its Service gone at once and its pod `Terminating`, then nothing of it twenty seconds later.

- *Executed from a role container on 2026-10-24, for dispatch://INFRA-71*:
  the sequence's Job half (87 s to Ready on a cold machine, 10 s on a warm one), which is where the two waits come from:
  the single `wait` this section published before exited 1 at once with `error: no matching
  resources found`, because the Job's pod does not exist the instant the apply returns;
  and the reachability block, run as published then against a listener and against a port that refuses and then listens.
  And, *not run again since*: one deliberate breakage of each **enforced** rule above, put through the namespace's own admission server-side with nothing created, each refused naming the rule
  — the reachability label has no breakage to record, since admission does not check it, which is the whole of why that bullet is marked.
  (The credential-less gate and the reachability block against an address whose packets are dropped, on this list until then, were run again for dispatch://INFRA-215, above.)

- *Refused as published, and corrected on 2026-10-25*:
  until dispatch://INFRA-234 the Service manifest above selected the Job's pods by `job-name`, and the namespace's admission refuses that, naming the rule that a Service there selects by `batch.kubernetes.io/controller-uid` at its owning Job's uid and by nothing else.
  Both forms were put through `kubectl create --dry-run=server` with nothing created: the old one refused, the one above admitted.

What a workload there cannot do, so nobody plans around it:
it cannot mount the issue's disk, which belongs to another namespace, to one node at a time and to one pod, and a role may not run a command inside its pod
— the grant is create, read, follow and delete, never `exec`.
A formatter started that way would never see the file it would format, so **a tool that works on the checkout does not belong here**:
those are the image's own clients, or arrive through its package runners onto the pod's own disk, which every role of the issue shares for as long as that pod runs.
That is also why the two notes recording `kubectl auth can-i` answering `no` are not contradicted here (`a-pod-rehearses-a-checkpoints-own-readers-…-LEGION-578.md` in `docs/solutions/legion/`, and `prove-a-published-worker-image-from-a-pod-…-LEGION-764.md` in `docs/solutions/testing/`):
each answers for a different verb — creating a Sandbox, creating a pod, `exec` into one
— in the namespace Legion's own pods run in, which this changes nothing about.

Two costs are shared and are the reason a role cleans up after itself rather than waiting for a deadline.
One quota covers that whole namespace and is shared with the team's builds, so a workload left running is charged against both:
measured on 2026-10-25, the namespace's quota for Jobs counted `requests.cpu` 4 for each of these workloads while it existed, 48 with twelve at once, and was back at 0 once the last of them was deleted.
And every project's issue pods run as the account that project's configuration names (`service_account`), and so does its daemon-launched controller's pod unless `controller_service_account` names another, so the agents of every project that names the same account hold one identity: a password written into a Job is readable by every other agent of that identity, and any of them may delete any workload there.
The other half is reach: the ingress rule admits the namespace Legion's pods run in rather than an identity, naming no pod and no port, so every pod there
— every project's agents, with a Kubernetes credential or without one
— reaches a labelled workload at its Service name, and the password in the Job, which every holder of the identity can read, is the only lock on it.
Narrowing the identity to a per-project one is dispatch://INFRA-153's work, not something to design around here.
