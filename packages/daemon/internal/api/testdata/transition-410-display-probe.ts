// PHASE 1 MEASUREMENT. The one question the transition decision turns on: when the daemon answers
// a route the released v35.2.2 client calls with 410 ROUTE_REMOVED and guidance in the body, do
// those words reach the operator's screen, or does the client swallow them as it swallows the
// daemon-contract hint?
//
// It answers with the released source itself, down to the layer the agent reads: the client's own
// thrown error, and the text the released tool layer renders from it (toolFailure/messageFor),
// which is the string the session puts on screen.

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
}

interface Step {
  readonly step: string;
  readonly ok: boolean;
  readonly error?: string;
  readonly status?: number | null;
  readonly code?: string | null;
  // detail is the body's own error text as the client kept it.
  readonly detail?: string | null;
  readonly refusalShape?: boolean | null;
  readonly routeNotServed?: boolean;
  // message is the client's thrown Error.message; screen is what the released tool layer renders
  // for the agent to read, and isError says the tool reported a failure.
  readonly message?: string;
  readonly screen?: string;
  readonly isError?: boolean;
}

const raw = process.env.DISPLAY_PROBE_REQUEST;
if (raw === undefined || raw === "") {
  console.error("DISPLAY_PROBE_REQUEST holds the request this driver answers");
  process.exit(2);
}
const request = JSON.parse(raw) as Request;

// Runtime-selected module paths: the released source the Go test extracted, never this checkout's.
const clientModule = await import(`${request.tree}/packages/pi-shared/src/daemon-client.ts`);
const phaseOps = await import(`${request.tree}/packages/pi-shared/src/legion-phase-ops.ts`);
const toolResult = await import(`${request.tree}/packages/pi-shared/src/tool-result.ts`);

const client = clientModule.createLegionDaemonClient(request.daemon, {
  pluginContract: request.pluginContract,
});

interface ReleasedApiError {
  readonly status: number;
  readonly code?: string;
  readonly detail: string;
  readonly refusalShape: boolean;
}

interface RenderedToolResult {
  readonly content: readonly { readonly type: string; readonly text?: string }[];
  readonly isError?: boolean;
}

const steps: Step[] = [];
async function step(name: string, run: () => Promise<unknown>): Promise<void> {
  try {
    await run();
    steps.push({ step: name, ok: true });
  } catch (error) {
    const api: ReleasedApiError | undefined =
      error instanceof clientModule.LegionDaemonApiError ? (error as ReleasedApiError) : undefined;
    // The released tool layer's own rendering of this error: tools.ts answers a failed operation
    // with toolFailure(error), and this is the text block it puts in the result.
    const rendered = toolResult.toolFailure(error) as RenderedToolResult;
    steps.push({
      step: name,
      ok: false,
      error: error instanceof Error ? error.constructor.name : typeof error,
      status: api?.status ?? null,
      code: api?.code ?? null,
      detail: api?.detail ?? null,
      refusalShape: api?.refusalShape ?? null,
      routeNotServed: clientModule.routeNotServed(error) === true,
      message: error instanceof Error ? error.message : String(error),
      screen: rendered.content.map((block) => block.text ?? "").join(""),
      isError: rendered.isError === true,
    });
  }
}

// Each call spends its own grant, minted before the step so that a mint's own request is never
// counted as the call under test.
const grants: string[] = [];
for (let i = 0; i < 2; i++) grants.push(await phaseOps.mintClaimGrant(client, request.claim));

await step("waveRelease", () =>
  client.waveRelease({ grantId: grants[0] ?? "", issues: [...request.releaseIssues] })
);
await step("childRerun", () => client.childRerun({ grantId: grants[1] ?? "", issue: request.rerunIssue }));

console.log(JSON.stringify({ steps }));

export {};
