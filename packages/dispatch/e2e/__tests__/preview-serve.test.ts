/** e2e/preview/serve.sh's `serve` and e2e/preview/tailnet-join.sh, run against stand-ins first on
 *  PATH: `kubectl` (the MultiKueue manager and one build worker), `curl` and `tailscale`. The
 *  serving Job runs as builds/dispatch-preview-serve and its pod joins the tailnet as
 *  tag:dispatch-preview with its own projected token, through the client id of its cluster's
 *  issuer (theorem-labs/agent-infra's root/dispatchpreviewtailnet.go). No Tailscale API key is
 *  read, minted or put in the Job. */
import { afterEach, beforeEach, expect, test } from "bun:test";
import { chmod, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const preview = `${import.meta.dir}/../preview`;
const audience = "theorem.dev/tailnet/dispatch-preview-serve";
const dispatchIssuer =
  "https://container.googleapis.com/v1/projects/theorem-agent-infra/locations/us-west1/clusters/dispatch";
const centralIssuer =
  "https://container.googleapis.com/v1/projects/theorem-agent-infra/locations/us-central1/clusters/theorem-us-central1";
const dispatchClient = "kDispatchServeClient1";
const centralClient = "kCentralServeClient2";
const archiveBucket = "example-preview-builds";
/** A key of Tailscale's API-key shape, put together here so the file holds none. */
const apiKey = ["tskey", "api", "kAbCdEfGh1CNTRL", "0123456789abcdef"].join("-");

let dir: string;

/** A stand-in first on PATH: `name` runs `body` as a bash script. */
async function standIn(name: string, body: string): Promise<void> {
  const path = join(dir, "bin", name);
  await writeFile(path, `#!/usr/bin/env bash\n${body}\n`);
  await chmod(path, 0o755);
}

async function readOr(path: string, otherwise: string): Promise<string> {
  try {
    return await readFile(path, "utf8");
  } catch {
    return otherwise;
  }
}

async function run(argv: string[], env: Record<string, string>) {
  const child = Bun.spawn(argv, {
    env: { PATH: `${dir}/bin:${process.env.PATH}`, HOME: dir, TMPDIR: dir, STUB_DIR: dir, ...env },
    stderr: "pipe",
    stdout: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stderr, stdout };
}

beforeEach(async () => {
  dir = await mkdtemp(join(tmpdir(), "preview-serve-"));
  await mkdir(join(dir, "bin"));
  await mkdir(join(dir, "logs"));
  // The manager is the current context and one worker runs the Job. Each create's manifest is
  // kept, since serve.sh removes its own copy.
  await standIn(
    "kubectl",
    `printf '%s\\n' "$*" >> "$STUB_DIR/kubectl.log"
args=("$@")
file=''
for ((i = 0; i < \${#args[@]}; i++)); do [ "\${args[i]}" = -f ] && file=\${args[i+1]}; done
case "$*" in
  "config current-context") echo manager ;;
  "config get-contexts -o name") printf 'manager\\nworker\\n' ;;
  *"create --dry-run=server"*) cp "$file" "$STUB_DIR/dry-run.yaml"; printf kueue.x-k8s.io/multikueue ;;
  *" create -f "*) cp "$file" "$STUB_DIR/created.yaml"; printf dispatch-preview-serve-abcde ;;
  "--context worker -n builds get job dispatch-preview-serve-abcde") ;;
  *"get pods -l"*) printf dispatch-preview-serve-abcde-xyz12 ;;
  *"get pod "*) printf Running ;;
  *"logs -f"*) if [ "\${STUB_BUILD:-0}" = 1 ]; then
      echo "PREVIEW-BUILT {}"
    else
      echo "PREVIEW-OPEN https://dispatch-preview-infra-6968.example.ts.net/"
    fi ;;
  *" delete job "*) ;;
  *) echo "kubectl stand-in: unexpected: $*" >&2; exit 3 ;;
esac`
  );
  await standIn("curl", `printf '%s\\n' "$*" >> "$STUB_DIR/curl.log"\nexit 22`);
  // tailscale prints what it is given, sleeps STUB_TAILSCALE_SLEEP seconds and exits
  // STUB_TAILSCALE_EXIT.
  await standIn(
    "tailscale",
    `printf '%s\\n' "$*" >> "$STUB_DIR/tailscale.log"
sleep "\${STUB_TAILSCALE_SLEEP:-0}"
if [ "\${STUB_TAILSCALE_EXIT:-0}" != 0 ]; then echo "backend error: invalid key: identity token refused"; fi
exit "\${STUB_TAILSCALE_EXIT:-0}"`
  );
  await writeFile(
    join(dir, "receipt.json"),
    JSON.stringify({
      commit: "c6d2259e456ca7adeece10885fcb0fae900dba49",
      generation: "1797761780279464",
      object: `gs://${archiveBucket}/out/infra/dispatch-preview/c6d2259e/runtime.tar.zst`,
      sha256: "ab5db8a994a8404e4b1eb7fce6368bf99d979232237d6d160fd42ce70fd2155e",
    })
  );
});

afterEach(async () => {
  await rm(dir, { force: true, recursive: true });
});

const serveEnv = () => ({
  KUBECONFIG: join(dir, "kubeconfig"),
  OMP_SESSION_ID: "01a280fc-a1a4-733f-b0ea-4c6dc87b626d",
  PREVIEW_ARCHIVE_BUCKET: archiveBucket,
  PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL: centralClient,
  PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH: dispatchClient,
  TAILSCALE_API_KEY: apiKey,
});

type Container = {
  env: { name: string; value?: string }[];
  volumeMounts: { name: string; mountPath: string; readOnly?: boolean }[];
};
type Volume = {
  name: string;
  projected?: { sources: { serviceAccountToken?: { audience?: string; path: string } }[] };
};
type Job = {
  metadata: { generateName: string };
  spec: {
    template: {
      spec: {
        automountServiceAccountToken: boolean;
        containers: Container[];
        serviceAccountName: string;
        volumes: Volume[];
      };
    };
  };
};

test("serve creates a Job of builds/dispatch-preview-serve with its tailnet token and client ids, and no Tailscale key", async () => {
  const result = await run(
    ["bash", `${preview}/serve.sh`, "serve", join(dir, "receipt.json")],
    serveEnv()
  );
  expect(result.stderr).not.toContain("serve.sh:");
  expect(result.code).toBe(0);
  expect(result.stdout).toContain(
    "PREVIEW-READY job=dispatch-preview-serve-abcde https://dispatch-preview-infra-6968.example.ts.net/"
  );
  // No call to Tailscale's API, and the API key reaches neither the Job nor any command.
  expect(await readOr(join(dir, "curl.log"), "")).toBe("");
  const created = await readFile(join(dir, "created.yaml"), "utf8");
  const kubectl = await readFile(join(dir, "kubectl.log"), "utf8");
  for (const text of [created, kubectl, result.stdout, result.stderr])
    expect(text).not.toContain(apiKey);
  expect(await readFile(join(dir, "dry-run.yaml"), "utf8")).toBe(created);

  const job = Bun.YAML.parse(created) as Job;
  expect(job.metadata.generateName).toBe("dispatch-preview-serve-");
  const pod = job.spec.template.spec;
  expect(pod.serviceAccountName).toBe("dispatch-preview-serve");
  expect(pod.automountServiceAccountToken).toBe(false);
  const tokens = pod.volumes.filter((volume) =>
    volume.projected?.sources.some((source) => source.serviceAccountToken !== undefined)
  );
  expect(tokens).toHaveLength(1);
  const token = tokens[0];
  expect(token.projected?.sources).toEqual([{ serviceAccountToken: { audience, path: "token" } }]);
  const [container] = pod.containers;
  const mount = container.volumeMounts.find((each) => each.name === token.name);
  expect(mount).toMatchObject({ readOnly: true });
  const env = Object.fromEntries(container.env.map((each) => [each.name, each.value]));
  expect(env).toMatchObject({
    ARCHIVE_BUCKET: archiveBucket,
    PREVIEW_TAILNET_TOKEN: `${mount?.mountPath}/token`,
    PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL: centralClient,
    PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH: dispatchClient,
  });
  expect(Object.keys(env).filter((name) => /AUTHKEY|API_KEY/.test(name))).toEqual([]);
});

test("build passes the configured archive bucket to its Job", async () => {
  const result = await run(
    [
      "bash",
      `${preview}/serve.sh`,
      "build",
      "c6d2259e456ca7adeece10885fcb0fae900dba49",
      join(dir, "build.json"),
    ],
    { ...serveEnv(), STUB_BUILD: "1" }
  );
  expect(result.code).toBe(0);
  const created = await readFile(join(dir, "created.yaml"), "utf8");
  const job = Bun.YAML.parse(created) as Job;
  expect(job.spec.template.spec.containers[0].env).toContainEqual({
    name: "ARCHIVE_BUCKET",
    value: archiveBucket,
  });
});

test("serve refuses a receipt from a different archive bucket before creating a Job", async () => {
  const result = await run(["bash", `${preview}/serve.sh`, "serve", join(dir, "receipt.json")], {
    ...serveEnv(),
    PREVIEW_ARCHIVE_BUCKET: "example-other-builds",
  });
  expect(result.code).not.toBe(0);
  expect(result.stderr).toContain("PREVIEW_ARCHIVE_BUCKET");
  expect(await readOr(join(dir, "kubectl.log"), "")).not.toContain("create");
});

test("serve refuses to start without the bucket or either client id before creating a Job", async () => {
  for (const missing of [
    "PREVIEW_ARCHIVE_BUCKET",
    "PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH",
    "PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL",
  ]) {
    await rm(join(dir, "kubectl.log"), { force: true });
    const env: Record<string, string> = { ...serveEnv() };
    delete env[missing];
    const result = await run(
      ["bash", `${preview}/serve.sh`, "serve", join(dir, "receipt.json")],
      env
    );
    expect(result.code).not.toBe(0);
    expect(result.stderr).toContain(missing);
    expect(await readOr(join(dir, "kubectl.log"), "")).not.toContain("create");
  }
  const malformed = await run(["bash", `${preview}/serve.sh`, "serve", join(dir, "receipt.json")], {
    ...serveEnv(),
    PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL: "a client id; with spaces",
  });
  expect(malformed.code).not.toBe(0);
  expect(malformed.stderr).toContain("PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL");
});

/** A ServiceAccount token of issuer `iss`, as the kubelet projects it: a JWT whose payload's
 *  base64url text holds - or _. Its signature is no concern of the pod. */
function projectedToken(iss: string): string {
  const header = { alg: "RS256", kid: "k1" };
  const payload = {
    aud: [audience],
    iss,
    sub: "system:serviceaccount:builds:dispatch-preview-serve",
    x: "~~~>>>???",
  };
  return [
    ...[header, payload].map((part) => Buffer.from(JSON.stringify(part)).toString("base64url")),
    "c2lnbmF0dXJl",
  ].join(".");
}

async function joinTailnet(token: string | undefined, env: Record<string, string> = {}) {
  const tokenPath = join(dir, "tailnet", "token");
  await mkdir(join(dir, "tailnet"), { recursive: true });
  if (token !== undefined) await writeFile(tokenPath, token);
  const result = await run(
    ["bash", "-c", 'source "$1" && tailnet_join', "join", `${preview}/tailnet-join.sh`],
    {
      LOGS: join(dir, "logs"),
      PREVIEW_HOSTNAME: "dispatch-preview-infra-6968",
      PREVIEW_TAILNET_TOKEN: tokenPath,
      PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL: centralClient,
      PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH: dispatchClient,
      TAILSCALE_SOCKET: join(dir, "tailscaled.sock"),
      ...env,
    }
  );
  return { ...result, tailscale: await readOr(join(dir, "tailscale.log"), ""), tokenPath };
}

for (const [issuer, client] of [
  [dispatchIssuer, dispatchClient],
  [centralIssuer, centralClient],
] as const) {
  test(`the pod joins as tag:dispatch-preview with the client id of ${issuer.split("/").pop()}'s issuer`, async () => {
    const token = projectedToken(issuer);
    const result = await joinTailnet(token);
    expect(result.stdout).toBe("");
    expect(result.code).toBe(0);
    const args = result.tailscale.trim().split(" ");
    expect(args).toEqual([
      `--socket=${join(dir, "tailscaled.sock")}`,
      "up",
      "--timeout=120s",
      `--client-id=${client}?ephemeral=true&preauthorized=true`,
      `--id-token=file:${result.tokenPath}`,
      "--advertise-tags=tag:dispatch-preview",
      "--hostname=dispatch-preview-infra-6968",
      "--accept-dns=false",
      "--accept-routes=false",
    ]);
    // The token goes to tailscale as a file, and into no argument and no output.
    for (const text of [result.tailscale, result.stdout, result.stderr])
      expect(text).not.toContain(token);
  });
}

test("the pod refuses a token of another issuer, and runs no tailscale", async () => {
  const result = await joinTailnet(projectedToken("https://kubernetes.default.svc.cluster.local"));
  expect(result.code).toBe(1);
  expect(result.stdout).toContain("PREVIEW-TAILSCALE-JOIN step=issuer");
  expect(result.stdout).toContain("https://kubernetes.default.svc.cluster.local");
  expect(result.tailscale).toBe("");
});

test("the pod names the step of each other failure", async () => {
  const rows: [string, string | undefined, Record<string, string>, string][] = [
    ["no token file", undefined, {}, "step=token"],
    ["an empty token", "", {}, "step=token"],
    ["a token that is no JWT", "not-a-token", {}, "step=issuer"],
    [
      "no client id for the issuer",
      projectedToken(dispatchIssuer),
      { PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH: "" },
      "step=client-id",
    ],
    [
      "a malformed client id",
      projectedToken(centralIssuer),
      { PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL: "id?tags=x" },
      "step=client-id",
    ],
  ];
  for (const [name, token, env, step] of rows) {
    await rm(join(dir, "tailnet"), { force: true, recursive: true });
    await rm(join(dir, "tailscale.log"), { force: true });
    const result = await joinTailnet(token, env);
    expect({ name, code: result.code }).toEqual({ name, code: 1 });
    expect(result.stdout).toContain(`PREVIEW-TAILSCALE-JOIN ${step}`);
    expect({ name, tailscale: result.tailscale }).toEqual({ name, tailscale: "" });
  }

  await rm(join(dir, "tailscale.log"), { force: true });
  const refused = await joinTailnet(projectedToken(dispatchIssuer), { STUB_TAILSCALE_EXIT: "1" });
  expect(refused.code).toBe(1);
  expect(refused.stdout).toContain("PREVIEW-TAILSCALE-JOIN step=tailscale-up");
  expect(refused.stdout).toContain("backend error: invalid key: identity token refused");

  await rm(join(dir, "tailscale.log"), { force: true });
  const stalled = await joinTailnet(projectedToken(dispatchIssuer), {
    PREVIEW_TAILSCALE_UP_TIMEOUT: "1",
    STUB_TAILSCALE_EXIT: "1",
    STUB_TAILSCALE_SLEEP: "1.2",
  });
  expect(stalled.code).toBe(1);
  expect(stalled.stdout).toContain("PREVIEW-TAILSCALE-JOIN step=tailscale-up-timeout");
  expect(stalled.tailscale).toContain("--timeout=1s");
});
