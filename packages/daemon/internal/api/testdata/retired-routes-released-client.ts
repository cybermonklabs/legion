// The driver of TestTheReleasedV3522ClientMeetsTheRetiredRoutes. It runs the client of an
// already-released Legion plugin, the source at the git tag legion-v35.2.2, against a daemon that
// the Go test serves on a real port, and prints one JSON line naming what each call answered.
//
// The test extracts that release's source into a directory of its own and names it in the
// request, so the module path exists only at run time. A static import would load the client of
// the checkout under test, which is the one client this proof must not run: the whole question is
// what a binary built before the retirement does against a daemon that has made it.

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
  readonly releaseIssues: readonly string[];
  readonly rerunIssue: string;
  readonly requestId: string;
  readonly reason: string;
}

interface Sent {
  readonly method: string;
  readonly url: string;
  readonly headers: Record<string, string>;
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
  readonly refusalShape?: boolean | null;
  readonly routeNotServed?: boolean;
  readonly message?: string;
  readonly sent?: Sent;
}

const raw = process.env.RETIRED_ROUTES_CLIENT_REQUEST;
if (raw === undefined || raw === "") {
  console.error("RETIRED_ROUTES_CLIENT_REQUEST holds the request this driver answers");
  process.exit(2);
}
const request = JSON.parse(raw) as Request;

// Runtime-selected module paths: the released source the Go test extracted. See the file comment.
const clientModule = await import(`${request.tree}/packages/pi-shared/src/daemon-client.ts`);
const phaseOps = await import(`${request.tree}/packages/pi-shared/src/legion-phase-ops.ts`);

const sent: Sent[] = [];
const CREDENTIAL_FIELDS: Record<string, true> = {
  secret: true,
  grantId: true,
  bootToken: true,
  claimToken: true,
};

// The shape the client sent, with every credential value replaced. The question this proof asks
// is which route the released client calls and what it puts in the body, not what the test's own
// throwaway grant was, and a failing run prints this.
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
    const headers: Record<string, string> = {};
    for (const [name, value] of Object.entries(init?.headers ?? {})) {
      headers[name] = name === "Authorization" ? "<redacted>" : String(value);
    }
    sent.push({
      method: init?.method ?? "GET",
      url: String(input),
      headers,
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

// The error the released client raises for a refusal it could read, by its own fields. The
// released modules load at run time, so their types are not this checkout's to read.
interface ReleasedApiError {
  readonly status: number;
  readonly code?: string;
  readonly detail: string;
  readonly refusalShape: boolean;
}

function described(error: unknown): Omit<Step, "step" | "ok" | "sent"> {
  const api: ReleasedApiError | undefined =
    error instanceof clientModule.LegionDaemonApiError ? (error as ReleasedApiError) : undefined;
  return {
    error: error instanceof Error ? error.constructor.name : typeof error,
    status: api?.status ?? null,
    code: api?.code ?? null,
    detail: api?.detail ?? null,
    refusalShape: api?.refusalShape ?? null,
    routeNotServed: clientModule.routeNotServed(error) === true,
    message: error instanceof Error ? error.message : String(error),
  };
}

const steps: Step[] = [];
async function step(name: string, run: () => Promise<unknown>): Promise<void> {
  const before = sent.length;
  try {
    const answer = await run();
    steps.push({ step: name, ok: true, answer: answer ?? null, sent: sent[before] });
  } catch (error) {
    steps.push({ step: name, ok: false, ...described(error), sent: sent[before] });
  }
}

let grantId = "";
// mintClaimGrant is the released plugin's own first move before release_children and rerun_child
// (packages/pi-legion/src/tools.ts at the tag): the grant and the call that spends it are one act.
await step("grant", async () => {
  grantId = await phaseOps.mintClaimGrant(client, request.claim);
  return { grantId: grantId === "" ? null : "minted" };
});
await step("waveRelease", () =>
  client.waveRelease({ grantId, issues: [...request.releaseIssues] })
);
await step("childRerun", () => client.childRerun({ grantId, issue: request.rerunIssue }));
await step("escalate", () =>
  client.escalate({ grantId, requestId: request.requestId, reason: request.reason })
);

console.log(JSON.stringify({ methods: Object.keys(client).length, steps }));

// This file imports nothing at author time, so it says here that it is a module: its top-level
// await needs that.
export {};
