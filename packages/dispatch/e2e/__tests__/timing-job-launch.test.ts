/** What `e2e/acceptance/timing-job-launch.sh`, the one launch path of every Job of the issue,
 *  renders and decides, with no cluster. Each row runs the script from a repository of its own
 *  that commits it and `timing-placement.sh`, so `--ref` names a commit that holds the wrapper the
 *  pod runs. Stand-ins stand first on PATH: `legion-remote-test` (its `--dry-run`, which writes the
 *  stored Job of `fixtures/timing-job-launch/dry-run.job.json` with the run's command, ref and
 *  artifacts directory, as the runner writes them), `kubectl` (the manager, which answers for each
 *  Job the file the row put in its state, and each create as the row scripts it) and `gcloud` (the
 *  store, a directory the row fills, its artifacts an archive of `out/` as the runner packs it).
 *
 *  The render rows check each rendered Job with jq: the committed timing label on the pod, the
 *  required pod anti-affinity against it, `size.theorem.dev/held`, the node selector on the
 *  committed machine type and the annotation that gives the Job to the cluster `TIMING_CLUSTER`
 *  names (none of these four on an --untimed Job), and the two downward-API values; then they run
 *  the Job's command as its pod would, after Kubernetes's `$(NAME)` expansion and in an
 *  environment of its own, and hold the placement it writes, before the command and after it, to
 *  the record checker.
 *  The lifecycle rows decide a stored launch from stored manager and store answers, a run whose
 *  command ended before its record and a record with no ended placement among them, end the
 *  placement a partial launch keeps where the manager's record ended its Job, retry a create as the
 *  manager answers it, run the thread comparison's launcher with a stand-in judge, and launch one to
 *  show that its follower is a durable runner and that a later step starts only once the store and
 *  the manager show the run collected, whatever became of the follower. */

import { expect, test } from "bun:test";
import {
  chmodSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary, runTool } from "@legion/test-fixtures/version-control-tools";
import {
  checkRecords,
  TIMING_INSTANCE_TYPE,
  TIMING_LABEL_KEY,
  TIMING_LABEL_VALUE,
} from "../acceptance/timing-record-check";
import { parsePressure } from "../inbox-open-press-record";
import { eventually, rowLimit, runBounded } from "./bounded-subprocess";
import { committed } from "./committed-tree";
import { dispatchPackage, type Printed, printed, said } from "./production-look-fixture";

const acceptance = join(dispatchPackage, "e2e/acceptance");
const fixtures = join(import.meta.dir, "fixtures/timing-job-launch");
const directories = temporaryDirectories("timing-job-launch");
const label = TIMING_LABEL_VALUE;
const held =
  "cpu, memory, ephemeral-storage: a timed run keeps the shape its recorded runs were measured in";
const fixture = (name: string) => readFileSync(join(fixtures, name), "utf8");
const quoted = (text: string) => `'${text.replaceAll("'", "'\\''")}'`;
/** The inputs the launch takes of where its Jobs run, each a made-up name. */
const cluster = "timing-cluster-example";
const namespace = "timing-namespace-example";
const computeClass = "timing-class-example";
/** Build B's commit as the thread comparison's launch is given it, a made-up one. */
const threadBase = "0123456789abcdef0123456789abcdef01234567";

const standIns = {
  "legion-remote-test": `#!/usr/bin/env bash
# legion-remote-test.sh --dry-run: the stored Job, with this run's id, command, ref and artifacts.
printf '%s\\n' "$*" >>"$STUB_STATE/runner-calls"
ref="" out="" sh="" artifacts="" namespace="" dry=false
while (($#)); do
  case $1 in
    --ref) ref=$2; shift ;;
    --out) out=$2; shift ;;
    --sh) sh=$2; shift ;;
    --artifacts) artifacts=$2; shift ;;
    --namespace) namespace=$2; shift ;;
    --dry-run) dry=true ;;
  esac
  shift
done
$dry || exit 70
n=$(($(cat "$STUB_STATE/runs" 2>/dev/null || echo 0) + 1))
echo "$n" >"$STUB_STATE/runs"
run=20261216T050000Z-0123456789ab-000$n
jq --arg ref "$ref" --arg sh "$sh" --arg artifacts "$artifacts" --arg run "$run" --arg namespace "$namespace" '
  .metadata.labels["legion-remote-test/run"] = $run
  | .metadata.namespace = $namespace
  | .metadata.annotations["legion-remote-test/ref"] = $ref
  | .spec.template.spec.containers |= map(.env |= (map(
      if .name == "RT_REF" then .value = $ref
      elif .name == "RT_RUN" or .name == "RT_STORE_KEY" then .value = $run
      elif .name == "RT_CMD" then .value = ($sh | gsub("\\\\$"; "$$"))
      elif .name == "RT_ARTIFACTS" then .value = $artifacts
      else . end) | map(select(.name != "RT_ARTIFACTS" or .value != ""))))' \\
  "$STUB_FIXTURES/dry-run.job.json" >"\${out%.log}.job.json"
`,
  kubectl: `#!/usr/bin/env bash
# The manager: a Job's answer is $STUB_STATE/manager/<name>.json, and no file is NotFound. The n-th
# create answers line n of $STUB_STATE/create-answers: ok (the default), conflict or forbidden
# (refused, nothing made), or cut (the Job made, the answer lost to the network).
printf 'KUBECONFIG=%s %s\\n' "\${KUBECONFIG:-}" "$*" >>"$STUB_STATE/kubectl-calls"
[[ $1 == -n ]] && shift 2
case $1 in
  create)
    try=$(($(cat "$STUB_STATE/creates" 2>/dev/null || echo 0) + 1))
    echo "$try" >"$STUB_STATE/creates"
    answer=$(sed -n "\${try}p" "$STUB_STATE/create-answers" 2>/dev/null)
    case \${answer:-ok} in
      conflict) echo 'Error from server (Conflict): Operation cannot be fulfilled on resourcequotas "builds": the object has been modified; please apply your changes to the latest version and try again' >&2; exit 1 ;;
      forbidden) echo 'Error from server (Forbidden): jobs.batch is forbidden: User cannot create resource "jobs"' >&2; exit 1 ;;
    esac
    n=$(($(cat "$STUB_STATE/jobs" 2>/dev/null || echo 0) + 1))
    echo "$n" >"$STUB_STATE/jobs"
    cp "$3" "$STUB_STATE/created-legion-rt-$n.json"
    [[ ! -f $STUB_STATE/on-create.json ]] || cp "$STUB_STATE/on-create.json" "$STUB_STATE/manager/legion-rt-$n.json"
    [[ $answer != cut ]] || { echo 'Unable to connect to the server: EOF' >&2; exit 1; }
    printf 'legion-rt-%s' "$n"
    ;;
  get)
    [[ ! -f $STUB_STATE/manager-error ]] || { cat "$STUB_STATE/manager-error" >&2; exit 1; }
    if [[ $2 == jobs ]]; then
      for made in "$STUB_STATE"/created-*.json; do
        [[ -f $made ]] || continue
        [[ $(jq -r '.metadata.labels["legion-remote-test/run"]' "$made") == "\${4#legion-remote-test/run=}" ]] || continue
        made=\${made##*/created-}
        printf '%s' "\${made%.json}"
        break
      done
      exit 0
    fi
    [[ -f $STUB_STATE/manager/$3.json ]] || { echo "Error from server (NotFound): jobs.batch \\"$3\\" not found" >&2; exit 1; }
    cat "$STUB_STATE/manager/$3.json"
    ;;
  delete) rm -f "$STUB_STATE/manager/$3.json" ;;
esac
`,
  gcloud: `#!/usr/bin/env bash
# The store: gs://<bucket>/<path> is $STUB_STATE/store/<path>.
printf '%s\\n' "$*" >>"$STUB_STATE/gcloud-calls"
[[ ! -f $STUB_STATE/storage-error ]] || { cat "$STUB_STATE/storage-error" >&2; exit 1; }
local_of() { printf '%s' "$STUB_STATE/store/\${1#gs://*/}"; }
case $2 in
  ls)
    prefix=\${3%/} found=false
    for file in "$(local_of "$prefix")"/*; do
      [[ -f $file ]] || continue
      found=true
      echo "$prefix/\${file##*/}"
    done
    $found || { echo "ERROR: (gcloud.storage.ls) One or more URLs matched no objects." >&2; exit 1; }
    ;;
  cp) [[ $3 == -r ]] || cp "$(local_of "$3")" "$4" ;;
esac
`,
} as const;

/** The judge of the thread comparison, as inbox-thread-parity-launch.sh calls it: a plan that
 *  splits, no chosen pairs, and no pass. */
const judge = `#!/usr/bin/env bash
case " $* " in
  *" --plan "*) exit 0 ;;
  *" --chosen "*) echo '{"chosen":[]}' ;;
  *) exit 3 ;;
esac
`;

/** What inbox-thread-parity-launch.sh holds to the launch's commit beside the launch path: stand-ins
 *  of its verdict sources, which only the stand-in judge reads, and its fixed input file. */
const parityTree = {
  "packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.sh": readFileSync(
    join(acceptance, "inbox-thread-parity-launch.sh"),
    "utf8"
  ),
  "packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.json": '{"pairs":{"ab":4}}\n',
  ...Object.fromEntries(
    [
      "packages/dispatch/e2e/acceptance/inbox-thread-parity-judge.ts",
      "packages/dispatch/e2e/acceptance/inbox-thread-parity-compare.ts",
      "packages/dispatch/e2e/acceptance/inbox-thread-parity-stage-rules.ts",
      "packages/dispatch/e2e/inbox-thread-pair-observations.ts",
      "packages/dispatch/e2e/inbox-open-press-record.ts",
      "packages/dispatch/web/src/lib/inbox-open-end.ts",
      "packages/dispatch/web/src/lib/timestamps.ts",
      "packages/dispatch/web/src/lib/timing-contract.ts",
      "packages/dispatch/web/src/lib/seeded-delay.ts",
    ].map((path) => [path, "export {};\n"])
  ),
};

interface Rig {
  readonly dir: string;
  readonly repo: string;
  readonly head: string;
  readonly script: string;
  readonly state: string;
  /** A directory holding only the git binary `git` on this process's PATH runs, ahead of the
   *  system's directories on the PATH of the script and of the pod. */
  readonly tools: string;
  readonly env: Record<string, string>;
}

/** A repository holding the launch path (and, with `parity`, the thread comparison's launcher with
 *  a stand-in judge), the stand-ins, and an empty manager and store. */
async function rig({ parity = false } = {}): Promise<Rig> {
  const dir = directories();
  const repo = committed(directories, {
    ...Object.fromEntries(
      [
        "timing-job-launch.sh",
        "timing-placement.sh",
        "timing-label",
        "timing-instance-type",
        "timing-calibration.mjs",
      ].map((name) => [
        `packages/dispatch/e2e/acceptance/${name}`,
        readFileSync(join(acceptance, name), "utf8"),
      ])
    ),
    ...(parity ? parityTree : {}),
  });
  const versionControl = versionControlEnvironment(join(dir, "home"));
  const bin = join(dir, "bin");
  const tools = join(dir, "tools");
  const state = join(dir, "state");
  for (const path of [bin, tools, join(state, "manager"), join(dir, "tmp")])
    mkdirSync(path, { recursive: true });
  const git = await gitBinary(dir);
  symlinkSync(git, join(tools, "git"));
  const head = await runTool(git, repo, versionControl, ["rev-parse", "HEAD"]);
  for (const [name, text] of Object.entries({ ...standIns, ...(parity ? { bun: judge } : {}) })) {
    writeFileSync(join(bin, name), text);
    chmodSync(join(bin, name), 0o755);
  }
  return {
    dir,
    repo,
    head,
    script: join(repo, "packages/dispatch/e2e/acceptance/timing-job-launch.sh"),
    state,
    tools,
    env: {
      ...versionControl,
      ...(parity ? { DISPATCH_E2E_THREAD_BASE: threadBase } : {}),
      LEGION_REMOTE_TEST: join(bin, "legion-remote-test"),
      PATH: `${bin}:${tools}:${process.env.PATH ?? "/usr/bin:/bin"}`,
      STUB_FIXTURES: fixtures,
      STUB_STATE: state,
      TIMING_CLASS: computeClass,
      TIMING_CLUSTER: cluster,
      TIMING_KUBECONFIG: join(dir, "manager-kubeconfig"),
      TIMING_NAMESPACE: namespace,
      TIMING_POLL_SECONDS: "0.1",
      TMPDIR: join(dir, "tmp"),
    },
  };
}

/** The arguments of render and launch: the launch's terms, then the runner's arguments. */
const launchArgs = (
  out: string,
  side: string,
  ref: string,
  runner: readonly string[],
  { record = "placement.json", untimed = false } = {}
) => [
  "--ref",
  ref,
  "--side",
  side,
  ...(untimed ? ["--untimed"] : ["--held", held]),
  "--record",
  record,
  "--out",
  out,
  "--",
  ...runner,
];

const run = (r: Rig, args: readonly string[]): Promise<Printed> =>
  runBounded({
    argv: ["bash", r.script, ...args],
    bound: "short",
    cwd: r.dir,
    env: r.env,
    from: import.meta.url,
  }).then(printed);

const json = (path: string) => JSON.parse(readFileSync(path, "utf8"));

/** Each jq filter a rendered Job must answer true, given `$key`, `$value`, `$held`, `$type` and
 *  `$cluster`. */
const renderedChecks = {
  label: ".spec.template.metadata.labels[$key] == $value",
  antiAffinity: `.spec.template.spec.affinity.podAntiAffinity.requiredDuringSchedulingIgnoredDuringExecution
    | any(.topologyKey == "kubernetes.io/hostname" and .labelSelector == {matchLabels: {($key): $value}})`,
  held: '.spec.template.metadata.annotations["size.theorem.dev/held"] == $held',
  machineType: '.spec.template.spec.nodeSelector["node.kubernetes.io/instance-type"] == $type',
  cluster: '.spec.template.metadata.annotations["theorem.dev/cluster"] == $cluster',
  nodeName: `.spec.template.spec.containers[] | select(.name == "test") | .env
    | (map(.name) | index("NODE_NAME")) as $at
    | $at != null and .[$at].valueFrom == {fieldRef: {apiVersion: "v1", fieldPath: "spec.nodeName"}}
      and $at < (map(.name) | index("RT_CMD"))`,
  cpuRequest: `.spec.template.spec.containers[] | select(.name == "test") | .env
    | (map(.name) | index("TIMING_CPU_REQUEST_MILLIS")) as $at
    | $at != null
      and .[$at].valueFrom == {resourceFieldRef: {containerName: "test", resource: "requests.cpu", divisor: "1m"}}
      and $at < (map(.name) | index("RT_CMD"))`,
  command: `.spec.template.spec.containers[] | select(.name == "test") | .env[] | select(.name == "RT_CMD")
    | .value | startswith("export NODE_NAME=\\"$(NODE_NAME)\\" TIMING_CPU_REQUEST_MILLIS=\\"$(TIMING_CPU_REQUEST_MILLIS)\\" ")
      and contains("timing-placement.sh\\" run ")`,
};

function checked(file: string): Record<string, boolean> {
  return Object.fromEntries(
    Object.entries(renderedChecks).map(([name, filter]) => [
      name,
      Bun.spawnSync([
        "jq",
        "-e",
        "--arg",
        "key",
        TIMING_LABEL_KEY,
        "--arg",
        "value",
        label,
        "--arg",
        "held",
        held,
        "--arg",
        "type",
        TIMING_INSTANCE_TYPE,
        "--arg",
        "cluster",
        cluster,
        filter,
        file,
      ]).exitCode === 0,
    ])
  );
}

const added: Record<string, true> = {
  NODE_NAME: true,
  TIMING_CPU_REQUEST_MILLIS: true,
  TIMING_LABEL_VALUE: true,
};

/** The rendered Job with what render adds taken out again, which must be the runner's Job. */
function withoutAdditions(job: {
  spec: {
    template: {
      metadata: { labels: Record<string, string>; annotations: Record<string, string> };
      spec: {
        affinity?: unknown;
        nodeSelector: Record<string, string>;
        containers: { name: string; env: { name: string; value?: string }[] }[];
      };
    };
  };
}) {
  const template = job.spec.template;
  delete template.metadata.labels[TIMING_LABEL_KEY];
  delete template.metadata.annotations["size.theorem.dev/held"];
  delete template.metadata.annotations["theorem.dev/cluster"];
  delete template.spec.affinity;
  delete template.spec.nodeSelector["node.kubernetes.io/instance-type"];
  for (const container of template.spec.containers) {
    if (container.name !== "test") continue;
    container.env = container.env
      .filter((entry) => !(entry.name in added))
      .map((entry) =>
        entry.name === "RT_CMD"
          ? { ...entry, value: entry.value?.replace(/^export [^;]*; /, "") }
          : entry
      );
  }
  return job;
}

/** RT_CMD as the pod's bash reads it: Kubernetes expands each $(NAME) of an env value defined
 *  above it in the list and reads $$ as $; `downward` holds the values the downward API gives. */
function expandedCommand(job: string, downward: Record<string, string>): string {
  const rendered = json(job);
  const container = rendered.spec.template.spec.containers.find(
    (entry: { name: string }) => entry.name === "test"
  );
  const defined = new Map<string, string>();
  for (const entry of container.env as {
    name: string;
    value?: string;
    valueFrom?: { fieldRef?: { fieldPath: string } };
  }[]) {
    const labelPath = /^metadata\.labels\['(.+)'\]$/.exec(
      entry.valueFrom?.fieldRef?.fieldPath ?? ""
    );
    const value =
      entry.value === undefined
        ? labelPath?.[1] === TIMING_LABEL_KEY
          ? (rendered.spec.template.metadata.labels[TIMING_LABEL_KEY] ?? "")
          : (downward[entry.name] ?? "")
        : entry.value.replace(
            /\$\$|\$\(([A-Za-z_][A-Za-z0-9_]*)\)/g,
            (whole, name: string | undefined) =>
              whole === "$$" ? "$" : name === undefined ? whole : (defined.get(name) ?? whole)
          );
    defined.set(entry.name, value);
  }
  return defined.get("RT_CMD") ?? "";
}

/** Runs the expanded command as the runner's pod does: in the checkout, as `bash -c` under an
 *  environment of the runner's own (`env -i`), whose stall files are the row's. */
function asThePod(r: Rig, command: string, jobName: string, pressureRoot: string) {
  const environment = {
    ...versionControlEnvironment(join(r.dir, "pod-home")),
    PATH: `${r.tools}:${process.env.PATH ?? "/usr/bin:/bin"}`,
    PROOF_JOB_NAME: jobName,
    RT_CMD: command,
    RT_DIR: r.repo,
    RT_ROOT: r.repo,
    TIMING_PRESSURE_ROOT: pressureRoot,
    TMPDIR: join(r.dir, "tmp"),
  };
  return runBounded({
    argv: [
      "env",
      "-i",
      ...Object.entries(environment).map(([name, value]) => `${name}=${value}`),
      "bash",
      "-c",
      'cd "$RT_DIR" || exit 2\neval "$RT_CMD"',
    ],
    bound: "short",
    cwd: r.dir,
    from: import.meta.url,
  }).then(printed);
}

const stallFiles = {
  "proc/pressure/cpu": "some avg10=1.50 avg60=0.75 avg300=0.25 total=123456\n",
  "proc/pressure/io":
    "some avg10=0.10 avg60=0.20 avg300=0.30 total=987\nfull avg10=0.05 avg60=0.06 avg300=0.07 total=654\n",
  "sys/fs/cgroup/cpu.pressure":
    "some avg10=2.00 avg60=1.00 avg300=0.50 total=5555\nfull avg10=1.00 avg60=0.50 avg300=0.25 total=4444\n",
};
const cpuinfo = "processor\t: 0\nvendor_id\t: AuthenticAMD\nmodel name\t: AMD EPYC 9B45\n";
/** What `timing-calibration.mjs` answers on any machine: its five runs' durations vary, its work
 *  does not. */
const calibrationUnit = {
  check: 105824335,
  ms: expect.any(Number),
  runs: Array.from({ length: 5 }, () => expect.any(Number)),
};

test(
  "each rendered Job carries the label, the anti-affinity, the held annotation, the machine-type pin and both downward-API values, and its pod's command writes one placement the record checker passes",
  async () => {
    const r = await rig();
    const work = join(r.dir, "work");
    const runner = ["--browser", "--cpus", "6", "--cpu-request", "6", "--mem", "12Gi"];
    const press = join(work, "candidate/press");
    const candidate = await run(r, [
      "render",
      ...launchArgs(
        join(r.dir, "candidate"),
        "candidate",
        r.head,
        [
          ...runner,
          "--artifacts",
          join(work, "candidate"),
          "--sh",
          `out=${quoted(press)}; mkdir -p "$out" && cp ${quoted(join(fixtures, "run.json"))} "$out/run.json" && bash packages/dispatch/e2e/acceptance/timing-placement.sh end "$out/run.json"`,
        ],
        { record: "press/run.json" }
      ),
    ]);
    const base = await run(r, [
      "render",
      ...launchArgs(join(r.dir, "base"), "base", r.head, [
        ...runner,
        "--artifacts",
        join(work, "base"),
        "--sh",
        "echo the base recording",
      ]),
    ]);
    const twoBuild = await run(r, [
      "render",
      ...launchArgs(join(r.dir, "two-build"), "candidate", r.head, [
        ...runner,
        "--store-key",
        "thread-parity-fixture",
        "--artifacts",
        "/work/out",
        "--sh",
        "packages/dispatch/e2e/acceptance/inbox-thread-parity-job.sh --job 1 --jobs 2 --rounds 1",
      ]),
    ]);
    for (const [rendered, name] of [
      [candidate, "candidate"],
      [base, "base"],
      [twoBuild, "two-build"],
    ] as const) {
      expect(rendered.code, said(rendered)).toBe(0);
      const dir = join(r.dir, name);
      expect(checked(join(dir, "launched.json")), name).toEqual({
        label: true,
        antiAffinity: true,
        held: true,
        machineType: true,
        cluster: true,
        nodeName: true,
        cpuRequest: true,
        command: true,
      });
      expect(withoutAdditions(json(join(dir, "launched.json")))).toEqual(
        json(join(dir, "runner.job.json"))
      );
    }

    const pressureRoot = join(r.dir, "pressure");
    for (const [path, text] of Object.entries({ ...stallFiles, "proc/cpuinfo": cpuinfo })) {
      mkdirSync(join(pressureRoot, path, ".."), { recursive: true });
      writeFileSync(join(pressureRoot, path), text);
    }
    const ranCandidate = await asThePod(
      r,
      expandedCommand(join(r.dir, "candidate/launched.json"), {
        NODE_NAME: "node-a",
        TIMING_CPU_REQUEST_MILLIS: "6000",
      }),
      "legion-rt-candidate",
      pressureRoot
    );
    const ranBase = await asThePod(
      r,
      expandedCommand(join(r.dir, "base/launched.json"), {
        NODE_NAME: "node-b",
        TIMING_CPU_REQUEST_MILLIS: "6000",
      }),
      "legion-rt-base",
      pressureRoot
    );
    expect(ranCandidate.code, said(ranCandidate)).toBe(0);
    expect(ranBase.code, said(ranBase)).toBe(0);
    expect(ranBase.lines[1]).toBe("the base recording");

    const records = [
      { name: "candidate run.json", record: json(join(press, "run.json")) },
      { name: "candidate placement.json", record: json(join(work, "candidate/placement.json")) },
      { name: "base placement.json", record: json(join(work, "base/placement.json")) },
    ];
    const [runRecord, candidatePlacement, basePlacement] = records.map(
      ({ record }) => record.placement
    );
    expect(candidatePlacement).toEqual(runRecord);
    expect(ranCandidate.lines.filter((line) => line.startsWith("placement: "))).toEqual([
      `placement: ${JSON.stringify(runRecord)}`,
      `placement: ${JSON.stringify(runRecord)}`,
    ]);
    const started = JSON.parse(ranCandidate.lines[0]?.replace(/^placement-start: /, "") ?? "");
    expect({ ...started, pressure: started.pressure.end }).toEqual({
      ...runRecord,
      calibration: { ...runRecord.calibration, after: null },
      endedAt: null,
      pressure: null,
    });
    expect({ ...runRecord, startedAt: "", endedAt: "" }).toEqual({
      job: "legion-rt-candidate",
      runId: json(join(r.dir, "candidate/launch.json")).run,
      label: { key: TIMING_LABEL_KEY, value: label },
      node: "node-a",
      cpuRequestMillis: 6000,
      instanceType: TIMING_INSTANCE_TYPE,
      cpuModel: "AMD EPYC 9B45",
      builtCommit: r.head,
      side: "candidate",
      timed: true,
      calibration: { before: calibrationUnit, after: calibrationUnit },
      startedAt: "",
      endedAt: "",
      pressure: json(join(fixtures, "run.json")).pressure,
    });
    expect({
      side: basePlacement.side,
      node: basePlacement.node,
      start: basePlacement.pressure.start,
      end: basePlacement.pressure.end.node,
    }).toEqual({
      side: "base",
      node: "node-b",
      start: {
        at: basePlacement.pressure.start.at,
        node: {
          cpu: parsePressure(stallFiles["proc/pressure/cpu"]),
          io: parsePressure(stallFiles["proc/pressure/io"]),
        },
        cgroup: { cpu: parsePressure(stallFiles["sys/fs/cgroup/cpu.pressure"]), io: null },
      },
      end: {
        cpu: parsePressure(stallFiles["proc/pressure/cpu"]),
        io: parsePressure(stallFiles["proc/pressure/io"]),
      },
    });
    expect(
      checkRecords(records, { head: r.head, base: r.head, controls: [] }).map(
        ({ problems }) => problems
      )
    ).toEqual([[], [], []]);
  },
  rowLimit("short", "short", "short", "short", "short")
);

test(
  "an --untimed Job carries the label with no anti-affinity, no held annotation and no machine-type pin, and records timed false",
  async () => {
    const r = await rig();
    const work = join(r.dir, "work");
    const untimed = await run(r, [
      "render",
      ...launchArgs(
        join(r.dir, "untimed"),
        "candidate",
        r.head,
        ["--browser", "--artifacts", join(work, "untimed"), "--sh", "echo a functional run"],
        { untimed: true }
      ),
    ]);
    expect(untimed.code, said(untimed)).toBe(0);
    expect(checked(join(r.dir, "untimed/launched.json"))).toEqual({
      label: true,
      antiAffinity: false,
      held: false,
      machineType: false,
      cluster: false,
      nodeName: true,
      cpuRequest: true,
      command: true,
    });
    const ranUntimed = await asThePod(
      r,
      expandedCommand(join(r.dir, "untimed/launched.json"), {
        NODE_NAME: "node-c",
        TIMING_CPU_REQUEST_MILLIS: "2000",
      }),
      "legion-rt-untimed",
      join(r.dir, "pressure")
    );
    expect(ranUntimed.code, said(ranUntimed)).toBe(0);
    const untimedRecord = json(join(work, "untimed/placement.json"));
    expect(
      checkRecords([{ name: "untimed placement.json", record: untimedRecord }], {
        head: r.head,
        controls: [],
      })
    ).toEqual([{ name: "untimed placement.json", timed: false, problems: [] }]);
    expect([
      untimedRecord.placement.timed,
      untimedRecord.placement.cpuRequestMillis,
      untimedRecord.placement.instanceType,
      untimedRecord.placement.calibration,
    ]).toEqual([false, 2000, null, null]);
  },
  rowLimit("short", "short")
);

test(
  "a Job killed before its command ends keeps the start of its placement, printed and written before the command",
  async () => {
    const r = await rig();
    const work = join(r.dir, "work");
    const killed = await run(r, [
      "render",
      ...launchArgs(join(r.dir, "killed"), "candidate", r.head, [
        "--browser",
        "--artifacts",
        join(work, "killed"),
        "--sh",
        "kill -KILL $PPID",
      ]),
    ]);
    expect(killed.code, said(killed)).toBe(0);
    const ranKilled = await asThePod(
      r,
      expandedCommand(join(r.dir, "killed/launched.json"), {
        NODE_NAME: "node-d",
        TIMING_CPU_REQUEST_MILLIS: "6000",
      }),
      "legion-rt-killed",
      join(r.dir, "pressure")
    );
    const file = join(work, "killed/placement.json");
    const kept = existsSync(file) ? json(file).placement : null;
    expect(
      {
        code: ranKilled.code,
        starts: ranKilled.lines.filter((line) => line.startsWith("placement-start: ")).length,
        ends: ranKilled.lines.filter((line) => line.startsWith("placement: ")).length,
        node: kept?.node,
        endedAt: kept?.endedAt,
      },
      said(ranKilled)
    ).toEqual({ code: 137, starts: 1, ends: 0, node: "node-d", endedAt: null });
  },
  rowLimit("short", "short")
);

test(
  "render refuses a short ref, a ref without the placement wrapper and runner arguments the launch path owns, before any dry run",
  async () => {
    const r = await rig();
    const sh = ["--artifacts", "/work/out", "--sh", "true"];
    const cases: [string, readonly string[], string][] = [
      [
        "a short ref",
        launchArgs(join(r.dir, "a"), "candidate", r.head.slice(0, 8), sh),
        "full 40-hex commit",
      ],
      [
        "a ref without the wrapper",
        launchArgs(join(r.dir, "b"), "candidate", "f".repeat(40), sh),
        "holds no",
      ],
      [
        "a --namespace of the runner's",
        launchArgs(join(r.dir, "k"), "candidate", r.head, ["--namespace", "x", ...sh]),
        "name --namespace",
      ],
      [
        "a --class of the runner's",
        launchArgs(join(r.dir, "l"), "candidate", r.head, ["--class=x", ...sh]),
        "name --class",
      ],
      [
        "an --out of the runner's",
        launchArgs(join(r.dir, "c"), "candidate", r.head, ["--out", "x", ...sh]),
        "name --out",
      ],
      [
        "a --pr-base",
        launchArgs(join(r.dir, "d"), "candidate", r.head, ["--pr-base", "main", ...sh]),
        "--pr-base",
      ],
      [
        "no --sh last",
        launchArgs(join(r.dir, "e"), "candidate", r.head, ["--sh", "true", "--browser"]),
        "end with --sh <command>",
      ],
      ["another side", launchArgs(join(r.dir, "f"), "control", r.head, sh), "candidate or base"],
      [
        "a record outside the artifacts",
        launchArgs(join(r.dir, "h"), "candidate", r.head, sh, { record: "../run.json" }),
        "--record names",
      ],
      [
        "an untimed Job with a held reason",
        [
          "--ref",
          r.head,
          "--side",
          "candidate",
          "--untimed",
          "--held",
          held,
          "--record",
          "placement.json",
          "--out",
          join(r.dir, "i"),
          "--",
          ...sh,
        ],
        "takes no --held",
      ],
      [
        "a label value of the caller's",
        ["--label", "linux-3826-typo", ...launchArgs(join(r.dir, "j"), "candidate", r.head, sh)],
        "carries the label value of",
      ],
    ];
    for (const [name, args, reason] of cases) {
      const refused = await run(r, ["render", ...args]);
      expect(
        { code: refused.code, reason: refused.stderr.includes(reason) },
        `${name}: ${said(refused)}`
      ).toEqual({
        code: 64,
        reason: true,
      });
    }
    expect(existsSync(join(r.state, "runner-calls"))).toBe(false);
    const noArtifacts = await run(r, [
      "render",
      ...launchArgs(join(r.dir, "g"), "candidate", r.head, ["--sh", "true"]),
    ]);
    expect(
      { code: noArtifacts.code, reason: noArtifacts.stderr.includes("--artifacts") },
      said(noArtifacts)
    ).toEqual({
      code: 64,
      reason: true,
    });
  },
  rowLimit(
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short",
    "short"
  )
);

test(
  "render refuses a timed Job when TIMING_CLUSTER names no cluster, before any dry run, and renders an --untimed Job without it",
  async () => {
    const r = await rig();
    const { TIMING_CLUSTER: _unset, ...env } = r.env;
    const render = (args: readonly string[]) =>
      runBounded({
        argv: ["bash", r.script, "render", ...args],
        bound: "short",
        cwd: r.dir,
        env,
        from: import.meta.url,
      }).then(printed);
    const sh = ["--artifacts", "/work/out", "--sh", "true"];
    const refused = await render(launchArgs(join(r.dir, "timed"), "candidate", r.head, sh));
    expect(
      { code: refused.code, names: refused.stderr.includes("TIMING_CLUSTER") },
      said(refused)
    ).toEqual({ code: 64, names: true });
    expect(existsSync(join(r.state, "runner-calls"))).toBe(false);
    const untimed = await render(
      launchArgs(join(r.dir, "untimed"), "candidate", r.head, sh, { untimed: true })
    );
    expect(untimed.code, said(untimed)).toBe(0);
  },
  rowLimit("short", "short")
);

for (const [variable, untimed] of [
  ["TIMING_NAMESPACE", false],
  ["TIMING_NAMESPACE", true],
  ["TIMING_CLASS", false],
  ["TIMING_CLASS", true],
] as const) {
  test(
    `render refuses ${untimed ? "an --untimed" : "a timed"} Job when ${variable} is unset, before any dry run`,
    async () => {
      const r = await rig();
      const { [variable]: _unset, ...env } = r.env;
      const refused = await runBounded({
        argv: [
          "bash",
          r.script,
          "render",
          ...launchArgs(
            join(r.dir, "refused"),
            "candidate",
            r.head,
            ["--artifacts", "/work/out", "--sh", "true"],
            { untimed }
          ),
        ],
        bound: "short",
        cwd: r.dir,
        env,
        from: import.meta.url,
      }).then(printed);
      expect(
        {
          code: refused.code,
          names: refused.stderr.includes(variable),
          dryRun: existsSync(join(r.state, "runner-calls")),
        },
        said(refused)
      ).toEqual({ code: 64, names: true, dryRun: false });
    },
    rowLimit("short")
  );
}

/** What the store holds of a run: a file's text, or for artifacts.tar.gz the files of the
 *  --artifacts directory, which the runner packs by its own name (`-C <parent> <name>`). */
type Stored = Record<string, string | Record<string, string>>;

function storeRun(r: Rig, run: string, stored: Stored, packed = "out"): void {
  const store = join(r.state, "store/out/legion", run);
  mkdirSync(store, { recursive: true });
  for (const [name, content] of Object.entries(stored)) {
    if (typeof content === "string") {
      writeFileSync(join(store, name), content);
      continue;
    }
    const root = directories();
    for (const [path, text] of Object.entries(content)) {
      mkdirSync(join(root, packed, path, ".."), { recursive: true });
      writeFileSync(join(root, packed, path), text);
    }
    const tarred = Bun.spawnSync(["tar", "-czf", join(store, name), "-C", root, packed]);
    if (!tarred.success) throw new Error(`tar: ${tarred.stderr.toString()}`);
  }
}

/** A launch directory from the stored launch, with its --artifacts directory `artifacts`, the
 *  manager answering `manager` (or nothing, a Job gone) and having last seen `seen`, and the store
 *  holding `stored`. */
function storedLaunch(
  r: Rig,
  {
    manager,
    seen,
    stored,
    artifacts = "/work/out",
  }: { manager?: string; seen?: string; stored: Stored; artifacts?: string }
): string {
  const dir = join(r.dir, "launch");
  mkdirSync(dir);
  const launch = { ...json(join(fixtures, "launch.json")), artifacts };
  writeFileSync(join(dir, "launch.json"), `${JSON.stringify(launch)}\n`);
  if (manager !== undefined)
    copyFileSync(join(fixtures, manager), join(r.state, "manager/legion-rt-fixture.json"));
  if (seen !== undefined) copyFileSync(join(fixtures, seen), join(dir, "manager.json"));
  storeRun(r, launch.run, stored, artifacts.slice(artifacts.lastIndexOf("/") + 1));
  return dir;
}

/** The placement a pod log fixture printed last on a line that starts `prefix`. */
function printedPlacement(log: string, prefix: string): string {
  const line = fixture(log)
    .split("\n")
    .reverse()
    .find((entry: string) => entry.startsWith(prefix));
  return line?.slice(prefix.length) ?? "";
}
const endedPlacement = printedPlacement("pod-collected.pod-log.txt", "placement: ");
const startedPlacement = printedPlacement("pod-cut.pod-log.txt", "placement-start: ");
const recorded = {
  "press/run.json": `{"mode":"gate","seed":"small","placement":${endedPlacement}}\n`,
  "placement.json": `{"placement":${endedPlacement}}\n`,
};
const collectedStore: Stored = {
  "pod.log": fixture("pod-collected.pod-log.txt"),
  "artifacts.tar.gz": recorded,
};
const run1 = "job=legion-rt-fixture run=20261216T050000Z-0123456789ab-0001";
const exited = (code: number) =>
  fixture("pod-collected.pod-log.txt").replace(
    "LEGION_REMOTE_TEST_EXIT=0",
    `LEGION_REMOTE_TEST_EXIT=${code}`
  );

for (const [name, given, code, line] of [
  [
    "a Job that completed with its exit line and its record holding an ended placement is collected",
    { manager: "manager-complete.json", stored: collectedStore },
    0,
    `collected ${run1} manager=Complete exit=0`,
  ],
  [
    "a collected Job is still collected once the manager no longer holds it",
    { seen: "manager-complete.json", stored: collectedStore },
    0,
    `collected ${run1} manager=gone, last seen Complete exit=0`,
  ],
  [
    "a gate whose build failed stored a log, an exit and a placement, and no run.json: it is partial",
    {
      manager: "manager-failed.json",
      stored: {
        "pod.log": exited(2),
        "artifacts.tar.gz": {
          "placement.json": `{"placement":${endedPlacement}}\n`,
          "press/build.log": "error: the web app did not build\n",
        },
      },
    },
    1,
    `partial ${run1} manager=Failed exit=2 lacks=the placement in press/run.json`,
  ],
  [
    "a Job that failed with its log cut before the exit is partial",
    {
      manager: "manager-failed.json",
      stored: {
        "pod.log": fixture("pod-cut.pod-log.txt"),
        "artifacts.tar.gz": { "placement.json": `{"placement":${startedPlacement}}\n` },
      },
    },
    1,
    `partial ${run1} manager=Failed lacks=the exit line, the placement in press/run.json`,
  ],
  [
    "a Job that completed and stored no artifacts is partial",
    {
      manager: "manager-complete.json",
      stored: { "pod.log": fixture("pod-collected.pod-log.txt") },
    },
    1,
    `partial ${run1} manager=Complete exit=0 lacks=artifacts.tar.gz`,
  ],
  [
    "a Job gone from the manager with no start on record and nothing stored was never admitted",
    { seen: "manager-queued.json", stored: {} },
    5,
    `never-admitted ${run1} manager=gone, last seen queued lacks=pod.log, artifacts.tar.gz`,
  ],
  [
    "a Job no worker admitted is waiting",
    { manager: "manager-queued.json", stored: {} },
    3,
    `waiting ${run1} manager=queued`,
  ],
  [
    "an admitted Job that has not ended is running, whatever the store holds",
    { manager: "manager-running.json", stored: collectedStore },
    4,
    `running ${run1} manager=admitted`,
  ],
  [
    "a gate whose run.json holds no placement is partial",
    {
      manager: "manager-complete.json",
      stored: {
        "pod.log": fixture("pod-collected.pod-log.txt"),
        "artifacts.tar.gz": { "press/run.json": '{"mode":"gate","seed":"small"}\n' },
      },
    },
    1,
    `partial ${run1} manager=Complete exit=0 lacks=the placement in press/run.json`,
  ],
  [
    "a gate whose run.json holds a placement that never ended is partial",
    {
      manager: "manager-complete.json",
      stored: {
        "pod.log": fixture("pod-collected.pod-log.txt"),
        "artifacts.tar.gz": {
          "press/run.json": `{"mode":"gate","seed":"small","placement":${startedPlacement}}\n`,
        },
      },
    },
    1,
    `partial ${run1} manager=Complete exit=0 lacks=the placement in press/run.json`,
  ],
  [
    "a Job whose --artifacts directory lies deeper than /work/<name> is read under that directory's own name",
    { manager: "manager-complete.json", stored: collectedStore, artifacts: "/work/out/timing" },
    0,
    `collected ${run1} manager=Complete exit=0`,
  ],
] as const) {
  test(
    name,
    async () => {
      const r = await rig();
      const dir = storedLaunch(r, given);
      const status = await run(r, ["status", dir]);
      expect({ code: status.code, lines: status.lines }, said(status)).toEqual({
        code,
        lines: [line],
      });
    },
    rowLimit("short")
  );
}

test(
  "a manager or a store that does not answer decides nothing",
  async () => {
    const r = await rig();
    const dir = storedLaunch(r, { manager: "manager-complete.json", stored: collectedStore });
    writeFileSync(
      join(r.state, "storage-error"),
      "ERROR: (gcloud.storage.ls) There was a problem refreshing your current auth tokens\n"
    );
    const store = await run(r, ["status", dir]);
    writeFileSync(
      join(r.state, "manager-error"),
      "Unable to connect to the server: dial tcp: i/o timeout\n"
    );
    const manager = await run(r, ["status", dir]);
    expect([
      store.code,
      store.lines[0]?.split(":")[0],
      manager.code,
      manager.lines[0]?.split(":")[0],
    ]).toEqual([75, `unknown ${run1} manager=Complete`, 75, `unknown ${run1}`]);
  },
  rowLimit("short", "short")
);

/** What wait keeps of a partial launch: its outcome's first word, whether a later step started,
 *  and the placement it kept. */
async function waitedOn(r: Rig, dir: string) {
  const waited = await runBounded({
    argv: ["bash", "-c", 'bash "$0" wait "$1" && touch "$1/later"', r.script, dir],
    bound: "short",
    cwd: r.dir,
    env: r.env,
    from: import.meta.url,
  }).then(printed);
  return {
    code: waited.code,
    later: existsSync(join(dir, "later")),
    outcome: readFileSync(join(dir, "outcome"), "utf8").split(" ")[0],
    log: readFileSync(join(dir, "pod.log"), "utf8"),
    kept: existsSync(join(dir, "placement.json")) ? json(join(dir, "placement.json")) : null,
    deleted: !existsSync(join(r.state, "manager/legion-rt-fixture.json")),
    said: said(waited),
  };
}

const cutStore: Stored = {
  "pod.log": fixture("pod-cut.pod-log.txt"),
  "artifacts.tar.gz": { "placement.json": `{"placement":${startedPlacement}}\n` },
};

test(
  "a later step after wait does not start on a partial run, whose started placement is kept and ends at the manager's Failed time",
  async () => {
    const r = await rig();
    const { said: told, ...waited } = await waitedOn(
      r,
      storedLaunch(r, { manager: "manager-failed.json", stored: cutStore })
    );
    expect(waited, told).toEqual({
      code: 1,
      later: false,
      outcome: "partial",
      log: fixture("pod-cut.pod-log.txt"),
      kept: {
        placement: {
          ...JSON.parse(startedPlacement),
          endedAt: "2026-12-16T05:32:10Z",
          endedFrom: "manager.Failed.lastTransitionTime",
        },
      },
      deleted: true,
    });
  },
  rowLimit("short")
);

test(
  "a partial launch the manager lost after it showed the Job running ends at the first read that found it gone",
  async () => {
    const r = await rig();
    const dir = storedLaunch(r, { manager: "manager-running.json", stored: cutStore });
    const clock = join(r.dir, "bin/date");
    writeFileSync(
      clock,
      '#!/usr/bin/env bash\n# The clock: the time the row set last.\ncat "$STUB_STATE/now"\n'
    );
    chmodSync(clock, 0o755);
    const at = (time: string) => writeFileSync(join(r.state, "now"), `${time}\n`);
    at("2026-12-16T05:40:00Z");
    const seen = await run(r, ["status", dir]);
    rmSync(join(r.state, "manager/legion-rt-fixture.json"));
    at("2026-12-16T05:41:00Z");
    const lost = await run(r, ["status", dir]);
    at("2026-12-16T05:42:00Z");
    const { said: told, kept } = await waitedOn(r, dir);
    expect(
      {
        seen: seen.lines[0]?.split(" ")[0],
        lost: lost.lines[0]?.split(" ")[0],
        endedAt: kept?.placement.endedAt,
        endedFrom: kept?.placement.endedFrom,
      },
      `${said(seen)}\n${said(lost)}\n${told}`
    ).toEqual({
      seen: "running",
      lost: "partial",
      endedAt: "2026-12-16T05:41:00Z",
      endedFrom: "launcher.goneSeenAt",
    });
  },
  rowLimit("short", "short", "short")
);

test(
  "a partial launch the manager never showed keeps a placement with no end",
  async () => {
    const r = await rig();
    const { said: told, outcome, kept } = await waitedOn(r, storedLaunch(r, { stored: cutStore }));
    expect({ outcome, kept }, told).toEqual({
      outcome: "partial",
      kept: { placement: JSON.parse(startedPlacement) },
    });
  },
  rowLimit("short")
);

const announced = expect.stringMatching(
  /^timing-job-launch: Job timing-namespace-example\/legion-rt-1, run /
);
for (const [name, answers, code, creates, lines, job] of [
  [
    "a create cut off after the manager made the Job finds that Job by its run label and makes no second",
    "cut\n",
    0,
    1,
    [announced],
    "legion-rt-1",
  ],
  [
    "a create the quota refused with a Conflict is tried again",
    "conflict\nok\n",
    0,
    2,
    [announced],
    "legion-rt-1",
  ],
  ["a create the manager forbids is not tried again", "forbidden\n", 70, 1, [], undefined],
] as const) {
  test(
    name,
    async () => {
      const r = await rig();
      writeFileSync(join(r.state, "create-answers"), answers);
      const launch = await run(r, [
        "launch",
        ...launchArgs(join(r.dir, "launch"), "candidate", r.head, [
          "--browser",
          "--artifacts",
          "/work/out",
          "--sh",
          "true",
        ]),
      ]);
      const calls = readFileSync(join(r.state, "kubectl-calls"), "utf8").split("\n");
      expect(
        {
          code: launch.code,
          creates: calls.filter((call) => call.includes(" create -f ")).length,
          lines: launch.lines,
          job: json(join(r.dir, "launch/launch.json")).job,
        },
        `${launch.stdout}\n${launch.stderr}`
      ).toEqual({ code, creates, lines: [...lines], job });
    },
    rowLimit("short")
  );
}

for (const [name, smoke, timed] of [
  ["the thread comparison's smoke launches its Jobs --untimed", ["--pairs", "2"], false],
  ["the thread comparison's decisive launch launches its Jobs timed", [], true],
] as const) {
  test(
    name,
    async () => {
      const r = await rig({ parity: true });
      copyFileSync(join(fixtures, "manager-complete.json"), join(r.state, "on-create.json"));
      const sha = new Bun.CryptoHasher("sha256")
        .update(parityTree["packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.json"])
        .digest("hex");
      const out = join(r.dir, "parity");
      const launched = await runBounded({
        argv: [
          "bash",
          join(r.repo, "packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.sh"),
          "--ref",
          r.head,
          "--expect-sha256",
          sha,
          "--jobs",
          "1",
          "--rounds",
          "1",
          "--out",
          out,
          ...smoke,
        ],
        bound: "short",
        cwd: r.repo,
        env: r.env,
        from: import.meta.url,
      }).then(printed);
      const job = join(out, "job-1/launched.json");
      const terms = existsSync(job) ? json(join(out, "job-1/launch.json")) : {};
      const rendered = existsSync(job) ? checked(job) : {};
      const calls = join(r.state, "runner-calls");
      const runner = existsSync(calls) ? readFileSync(calls, "utf8") : "";
      const jobCommand = `DISPATCH_E2E_THREAD_BASE=${threadBase} packages/dispatch/e2e/acceptance/inbox-thread-parity-job.sh --job 1 --jobs 1 --rounds 1${smoke.length > 0 ? " --pairs 2" : ""}`;
      // The launch path hands the runner the Job's command as bash's `printf %q` writes it.
      const quotedCommand = Bun.spawnSync([
        "bash",
        "-c",
        'printf %q "$1"',
        "bash",
        jobCommand,
      ]).stdout.toString();
      expect(
        {
          label: rendered.label,
          antiAffinity: rendered.antiAffinity,
          cluster: rendered.cluster,
          held: existsSync(job)
            ? (
                json(job).spec.template.metadata.annotations["size.theorem.dev/held"] ?? ""
              ).startsWith("cpu, memory, ephemeral-storage: the thread comparison's decisive run")
            : undefined,
          namespace: runner.includes(` --namespace ${namespace} `),
          computeClass: runner.includes(` --class ${computeClass} `),
          timed: terms.timed,
          record: terms.record,
          command: runner.split("\n").some((call) => call.endsWith(` run ${quotedCommand}`)),
        },
        said(launched)
      ).toEqual({
        label: true,
        antiAffinity: timed,
        cluster: timed,
        held: timed,
        namespace: true,
        computeClass: true,
        timed,
        record: "builds.json",
        command: true,
      });
    },
    rowLimit("short")
  );
}

test(
  "the thread comparison's launch refuses a missing namespace or compute class, a missing or malformed build B commit, and a decisive launch a missing cluster, before any Job",
  async () => {
    const r = await rig({ parity: true });
    const sha = new Bun.CryptoHasher("sha256")
      .update(parityTree["packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.json"])
      .digest("hex");
    const answers = [];
    for (const [variable, smoke, given] of [
      ["TIMING_NAMESPACE", ["--pairs", "2"], undefined],
      ["TIMING_CLASS", ["--pairs", "2"], undefined],
      ["TIMING_CLUSTER", [], undefined],
      ["DISPATCH_E2E_THREAD_BASE", ["--pairs", "2"], undefined],
      ["DISPATCH_E2E_THREAD_BASE", [], threadBase.slice(1)],
    ] as const) {
      const { [variable]: _unset, ...unset } = r.env;
      const env = given === undefined ? unset : { ...unset, [variable]: given };
      const refused = await runBounded({
        argv: [
          "bash",
          join(r.repo, "packages/dispatch/e2e/acceptance/inbox-thread-parity-launch.sh"),
          "--ref",
          r.head,
          "--expect-sha256",
          sha,
          "--jobs",
          "1",
          "--rounds",
          "1",
          "--out",
          join(r.dir, `parity-${variable}-${given ?? "unset"}`),
          ...smoke,
        ],
        bound: "short",
        cwd: r.repo,
        env,
        from: import.meta.url,
      }).then(printed);
      answers.push({ variable, code: refused.code, names: refused.stderr.includes(variable) });
    }
    expect(answers).toEqual([
      { variable: "TIMING_NAMESPACE", code: 64, names: true },
      { variable: "TIMING_CLASS", code: 64, names: true },
      { variable: "TIMING_CLUSTER", code: 64, names: true },
      { variable: "DISPATCH_E2E_THREAD_BASE", code: 64, names: true },
      { variable: "DISPATCH_E2E_THREAD_BASE", code: 64, names: true },
    ]);
    expect(existsSync(join(r.state, "runner-calls"))).toBe(false);
  },
  rowLimit("short", "short", "short")
);

/** The process group and session of `pid`, and whether it is alive, from `/proc/<pid>/stat`. */
function stat(pid: number): { alive: boolean; group: number; session: number } {
  let text: string;
  try {
    text = readFileSync(`/proc/${pid}/stat`, "utf8");
  } catch {
    return { alive: false, group: 0, session: 0 };
  }
  const [state, , group, session] = text.slice(text.lastIndexOf(")") + 2).split(" ");
  return { alive: state !== "Z", group: Number(group), session: Number(session) };
}

/** Launches one Job whose manager answers `running` until the row says otherwise, and answers the
 *  launch directory and its follower's pid. `runBounded` kills every process that carries its
 *  token once its child ends, so the launch runs without it: the follower it leaves is the row's
 *  to stop, as a caller's shell leaves it running. */
async function launched(r: Rig): Promise<{ dir: string; pid: number }> {
  copyFileSync(join(fixtures, "manager-running.json"), join(r.state, "on-create.json"));
  const dir = join(r.dir, "launch");
  const launch = await runBounded({
    argv: [
      "env",
      "-u",
      "DISPATCH_E2E_BOUNDED_TOKENS",
      "bash",
      r.script,
      "launch",
      ...launchArgs(dir, "candidate", r.head, [
        "--browser",
        "--artifacts",
        "/work/out",
        "--sh",
        "true",
      ]),
    ],
    bound: "short",
    cwd: r.dir,
    env: r.env,
    from: import.meta.url,
  }).then(printed);
  expect(launch.code, said(launch)).toBe(0);
  expect(launch.lines[0]).toStartWith(`timing-job-launch: Job ${namespace}/legion-rt-1, run `);
  await eventually("the follower's pid", () => existsSync(join(dir, "follower.pid")));
  return { dir, pid: Number(readFileSync(join(dir, "follower.pid"), "utf8").trim()) };
}

/** Makes the manager and the store show the launched run collected, and answers the stored
 *  archive. */
function collect(r: Rig, dir: string): string {
  copyFileSync(join(fixtures, "manager-complete.json"), join(r.state, "manager/legion-rt-1.json"));
  const runId = json(join(dir, "launch.json")).run;
  storeRun(r, runId, collectedStore);
  return join(r.state, "store/out/legion", runId, "artifacts.tar.gz");
}

test(
  "launch's follower is a durable runner: a session of its own that reads nothing, writes only its log, outlives a hangup and collects the run",
  async () => {
    const r = await rig();
    const { dir, pid } = await launched(r);
    try {
      const follower = stat(pid);
      expect({
        session: follower.session,
        group: follower.group,
        input: readlinkSync(`/proc/${pid}/fd/0`),
        output: readlinkSync(`/proc/${pid}/fd/1`),
        errors: readlinkSync(`/proc/${pid}/fd/2`),
      }).toEqual({
        session: pid,
        group: pid,
        input: "/dev/null",
        output: realpathSync(join(dir, "follower.log")),
        errors: realpathSync(join(dir, "follower.log")),
      });
      expect(readFileSync(join(r.state, "kubectl-calls"), "utf8")).toContain(
        `KUBECONFIG=${r.env.TIMING_KUBECONFIG} -n ${namespace} create -f ${join(dir, "launched.json")}`
      );
      process.kill(-pid, "SIGHUP");
      const archive = collect(r, dir);
      await eventually("the follower's outcome", () => existsSync(join(dir, "outcome")));
      expect(readFileSync(join(dir, "outcome"), "utf8")).toStartWith("collected job=legion-rt-1 ");
      await eventually("the follower's end", () => !stat(pid).alive);
      expect({
        log: readFileSync(join(dir, "pod.log"), "utf8"),
        artifacts: readFileSync(join(dir, "artifacts.tar.gz")).equals(readFileSync(archive)),
        kept: json(join(dir, "placement.json")),
        deleted: !existsSync(join(r.state, "manager/legion-rt-1.json")),
      }).toEqual({
        log: fixture("pod-collected.pod-log.txt"),
        artifacts: true,
        kept: { placement: JSON.parse(endedPlacement) },
        deleted: true,
      });
    } finally {
      if (stat(pid).alive) process.kill(pid, "SIGKILL");
    }
  },
  rowLimit("short", "short", "short", "short")
);

test(
  "a follower that ended while its Job runs leaves the run running, and a later step starts only once the store and the manager show it collected",
  async () => {
    const r = await rig();
    const { dir, pid } = await launched(r);
    process.kill(pid, "SIGKILL");
    await eventually("the follower's end", () => !stat(pid).alive);
    const status = await run(r, ["status", dir]);
    expect({ code: status.code, first: status.lines[0]?.split(" ")[0] }, said(status)).toEqual({
      code: 4,
      first: "running",
    });
    const reads = () =>
      readFileSync(join(r.state, "kubectl-calls"), "utf8")
        .split("\n")
        .filter((line) => line.includes(" get job ")).length;
    const before = reads();
    const later = runBounded({
      argv: ["bash", "-c", 'bash "$0" wait "$1" && touch "$1/later"', r.script, dir],
      bound: "short",
      cwd: r.dir,
      env: r.env,
      from: import.meta.url,
    }).then(printed);
    await eventually("three reads of the running Job", () => reads() >= before + 3);
    expect(existsSync(join(dir, "later"))).toBe(false);
    collect(r, dir);
    const waited = await later;
    expect(
      {
        code: waited.code,
        later: existsSync(join(dir, "later")),
        outcome: readFileSync(join(dir, "outcome"), "utf8").split(" ")[0],
      },
      said(waited)
    ).toEqual({ code: 0, later: true, outcome: "collected" });
  },
  rowLimit("short", "short", "short", "short", "short", "short")
);
