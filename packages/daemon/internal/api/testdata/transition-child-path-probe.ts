// PHASE 1 MEASUREMENT, not a proof. The driver of
// TestWhetherTheReleasedClientCanStartAChildAfterTheRetirement. It asks one question of the
// already-released client at legion-v35.2.2: after the retirement takes waves/release and
// children/rerun away, has that client any call left that starts or restarts a child?
//
// It runs the released source the Go test extracted, never this checkout's client, for the same
// reason the sibling driver does: the question is about a binary built before the retirement.

interface ClaimInput {
  readonly sessionID: string;
  readonly secret: string;
  readonly tree: string;
  readonly issue: string;
}

interface Request {
  readonly tree: string;
  readonly daemon: string;
  readonly pluginContract: number;
  readonly claim: ClaimInput;
  readonly controllerGrants: readonly string[];
  readonly startedChildClaim: string;
  readonly unstartedChildClaim: string;
  readonly unstartedChild: string;
  readonly planArtifactId: string;
  readonly planVersion: number;
}

interface Sent {
  readonly method: string;
  readonly url: string;
  readonly body: string | null;
}

interface Step {
  readonly step: string;
  readonly ok: boolean;
  readonly answer?: unknown;
  readonly error?: string;
  readonly status?: number | null;
  readonly code?: string | null;
  readonly detail?: string | null;
  readonly routeNotServed?: boolean;
  readonly message?: string;
  readonly sent?: Sent | null;
  readonly reached: boolean;
}

const raw = process.env.CHILD_PATH_PROBE_REQUEST;
if (raw === undefined || raw === "") {
  console.error("CHILD_PATH_PROBE_REQUEST holds the request this driver answers");
  process.exit(2);
}
const request = JSON.parse(raw) as Request;

// Runtime-selected module paths: the released source the Go test extracted. See the file comment.
const clientModule = await import(`${request.tree}/packages/pi-shared/src/daemon-client.ts`);
const phaseOps = await import(`${request.tree}/packages/pi-shared/src/legion-phase-ops.ts`);

const sent: Sent[] = [];
const CREDENTIAL_FIELDS: Record<string, true> = { secret: true, grantId: true, bootToken: true };

function shapeOf(body: unknown): string | null {
  if (typeof body !== "string") return null;
  try {
    const read: unknown = JSON.parse(body);
    if (read === null || typeof read !== "object" || Array.isArray(read)) return body;
    const shown: Record<string, unknown> = {};
    for (const [name, value] of Object.entries(read as Record<string, unknown>)) {
      shown[name] = CREDENTIAL_FIELDS[name] === true ? "<redacted>" : value;
    }
    return JSON.stringify(shown);
  } catch {
    return body;
  }
}

const recording: typeof fetch = Object.assign(
  async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    sent.push({
      method: init?.method ?? "GET",
      url: String(input),
      body: shapeOf(init?.body),
    });
    return await fetch(input as RequestInfo, init);
  },
  { preconnect: fetch.preconnect }
);

const client = clientModule.createLegionDaemonClient(request.daemon, {
  pluginContract: request.pluginContract,
  fetch: recording,
});

interface ReleasedApiError {
  readonly status: number;
  readonly code?: string;
  readonly detail: string;
}

function described(error: unknown): Omit<Step, "step" | "ok" | "sent" | "reached"> {
  const api: ReleasedApiError | undefined =
    error instanceof clientModule.LegionDaemonApiError ? (error as ReleasedApiError) : undefined;
  return {
    error: error instanceof Error ? error.constructor.name : typeof error,
    status: api?.status ?? null,
    code: api?.code ?? null,
    detail: api?.detail ?? null,
    routeNotServed: clientModule.routeNotServed(error) === true,
    message: error instanceof Error ? error.message : String(error),
  };
}

const steps: Step[] = [];
async function step(name: string, run: () => Promise<unknown>): Promise<void> {
  const before = sent.length;
  try {
    const answer = await run();
    steps.push({ step: name, ok: true, answer: answer ?? null, sent: sent[before] ?? null, reached: sent.length > before });
  } catch (error) {
    // reached says whether the call left the client at all: a request the client's own schema
    // refuses never reaches the daemon, and that is a different answer from one the daemon gave.
    steps.push({ step: name, ok: false, ...described(error), sent: sent[before] ?? null, reached: sent.length > before });
  }
}

let controllerAt = 0;
const controllerGrant = (): string => request.controllerGrants[controllerAt++] ?? "";

// A call shaped the way a caller would have to shape it to name a child that never ran. The
// released client's own schemas decide whether it can be sent at all, so the cast is deliberate.
const asInput = (body: Record<string, unknown>): never => body as never;

// Every grant is minted outside the step that spends it. A mint is itself a request, so a step
// that minted its own grant would record a request it made even when the call under test never
// left the client, and `reached` would say the daemon answered when it never saw the call.
const architectGrants: string[] = [];
await step("grant", async () => {
  for (let i = 0; i < 8; i++) architectGrants.push(await phaseOps.mintClaimGrant(client, request.claim));
  return { minted: architectGrants.filter((id) => id !== "").length };
});
let architectAt = 0;
const architectGrant = (): string => architectGrants[architectAt++] ?? "";

// 1. The agent actions, with the architect's own grant: the grant a retained architect session
//    holds. retryAgent and resumeAgent are the only surviving calls shaped like a restart.
await step("retryAgent(architect grant, claim of the child that never ran)", () =>
  client.retryAgent({ grantId: architectGrant(), claim: request.unstartedChildClaim })
);
await step("retryAgent(architect grant, claim of a child that is running)", () =>
  client.retryAgent({ grantId: architectGrant(), claim: request.startedChildClaim })
);
await step("resumeAgent(architect grant, claim of the child that never ran)", () =>
  client.resumeAgent({ grantId: architectGrant(), claim: request.unstartedChildClaim })
);

// 2. The shapes a caller would need to name an unstarted child by issue, role or plan task.
//    These test the released client's own surface, not the daemon's.
await step("retryAgent(architect grant, claim + planTask)", () =>
  client.retryAgent(
    asInput({ grantId: architectGrant(), claim: request.unstartedChildClaim, planTask: "implementer-1" })
  )
);
await step("retryAgent(architect grant, issue + role, no claim)", () =>
  client.retryAgent(
    asInput({ grantId: architectGrant(), issue: request.unstartedChild, role: "implementer" })
  )
);
await step("retryAgent(architect grant, issue + role + planTask)", () =>
  client.retryAgent(
    asInput({
      grantId: architectGrant(),
      issue: request.unstartedChild,
      role: "implementer",
      planTask: "implementer-1",
    })
  )
);

// 3. The same agent actions with a controller grant, which no retained worker plugin can mint:
//    the strongest case anyone could make for a surviving restart path.
await step("retryAgent(controller grant, claim of the child that never ran)", () =>
  client.retryAgent({ grantId: controllerGrant(), claim: request.unstartedChildClaim })
);
await step("resumeAgent(controller grant, claim of the child that never ran)", () =>
  client.resumeAgent({ grantId: controllerGrant(), claim: request.unstartedChildClaim })
);
await step("freshSession(controller grant, claim of the child that never ran)", () =>
  client.freshSession({ grantId: controllerGrant(), claim: request.unstartedChildClaim })
);
await step("retryAgent(controller grant, claim + planTask)", () =>
  client.retryAgent(
    asInput({
      grantId: controllerGrant(),
      claim: request.unstartedChildClaim,
      planTask: "implementer-1",
    })
  )
);

// 4. The two remaining calls that touch a child at all: one stops, one is the precondition the
//    replacement names.
await step("taskStop(architect grant, the child that never ran)", () =>
  client.taskStop({ grantId: architectGrant(), issue: request.unstartedChild, task: "implement" })
);
await step("planRegister(architect grant, the child that never ran)", () =>
  client.planRegister({
    grantId: architectGrant(),
    issue: request.unstartedChild,
    artifactId: request.planArtifactId,
    version: request.planVersion,
  })
);

console.log(JSON.stringify({ methods: Object.keys(client).length, steps }));

export {};
