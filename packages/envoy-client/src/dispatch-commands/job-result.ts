// packages/envoy-client/src/dispatch-commands/job-result.ts
//
// `dispatch result --project`, a CI job's record of its result of a check of the spec files: the
// one call of the `dispatch` command that runs as no session. `runDispatchCli` (dispatch-cli.ts)
// parses it and runs the local checks of its text, as for every command, and then hands it here
// (`isJobResult`, `jobResultCommand`).

import { SPEC_CHECK_RESULT_BOUND_MS, sleep } from "@legion/contracts";
import type { ParsedCommand } from "../dispatch-command";
import { ownIdentityDispatch } from "../dispatch-config";
import { checkDispatchCall, dispatchServerUrls } from "../dispatch-execute";
import {
  AirlockRefusedError,
  AirlockTunnelRefusedError,
  DISPATCH_WRITE_RETRY,
  DispatchClient,
  DispatchWriteLandedError,
  DispatchWriteUnsettledError,
  tokenNotChecked,
  writeOutcomeUnknown,
} from "../dispatch-http";
import { messageFor } from "../errors";
import { printable, printableJson, printableLine } from "../runner-log";
import { ToolInputError } from "../tool-input-errors";
import { OK, REFUSED, USAGE } from "./exit-codes";
import { specCheckResultCommand } from "./spec-check-results";

/** What `jobResultCommand` reads of the command's `DispatchCliIo` (dispatch-cli.ts). */
export interface JobResultIo {
  readonly cwd: string;
  readonly fetchImpl?: typeof fetch | undefined;
  readonly resultBound?: ResultBound | undefined;
  /** The `User-Agent` every Dispatch request of the call sends (`dispatchCommandUserAgent`). */
  readonly userAgent?: string | undefined;
}

/**
 * Whether `argv` is a CI job's `dispatch result --project` (`jobResultCommand`): the command
 * `result` with a `--project` flag, as `--project <KEY>` or `--project=<KEY>`. The parser reads a
 * word that starts with `--` as a flag and never as a value, so this is the call the parser
 * reads, and it is known before the parse, for an argv the parser refuses too.
 */
export function isJobResult(argv: readonly string[]): boolean {
  const [command, ...words] = argv;
  return (
    command === "result" &&
    words.some((word) => word === "--project" || word.startsWith("--project="))
  );
}

/** The code `{"write_outcome_unknown": <code>}` names: that of the write's last failure, the last
 *  answer of a DispatchWriteUnsettledError: a transport error's code such as ECONNRESET, or a
 *  refusal's such as HTTP_502, else that error's name, such as TimeoutError. */
function outcomeCode(error: unknown): string {
  const last: unknown = error instanceof DispatchWriteUnsettledError ? error.last : error;
  const code = typeof last === "object" && last !== null ? Reflect.get(last, "code") : undefined;
  if (typeof code === "string" && code !== "") return code;
  return last instanceof Error ? last.name : String(last);
}

/** The line `{"airlock_refused": {"status", "code", "said"}}` that `jobResultCommand` prints for a
 *  refusal of the airlock proxy before the write left it: the answer's status, 0 where it named
 *  none; its code, the answer's `Cipher-Proxy-Code`, which where it named none is null at the
 *  CONNECT (`AirlockTunnelRefusedError`, where a code not of the proxy's form counts as none) and
 *  `HTTP_<status>` inside the tunnel (`AirlockRefusedError`, `proxyOwnAnswer`); and `said`, the
 *  words a person reads, as a `printableLine`. A program reads the status and the code, and never
 *  the words. */
function airlockRefused(status: number, code: string | undefined, said: string): string {
  return printableJson(
    JSON.stringify({ airlock_refused: { status, code: code ?? null, said: printableLine(said) } })
  );
}

/**
 * `dispatch result --project`, a CI job's record of its result of a check of the spec files. The
 * job writes with the credential `DISPATCH_RESULTS_TOKEN` holds alone (`ownIdentityDispatch`): its
 * own GitHub Actions OIDC token, as `.github/actions/dispatch-results` gives it, or, under
 * `agent-secrets result-grant`, the proxy placeholder of its run. So it uses no host, no session,
 * no envoy.json, no AskGate and no listener, since a job has none of them, no other bearer or
 * person's sign-in, since the result must carry the identity of the run, and makes no trade. The
 * call's own argument check runs first, as for every command, so a refused call sends
 * nothing. It prints the stored result as JSON and exits 0, or prints Dispatch's refusal as
 * `<CODE>: <message>` and exits 1. A write that landed with its answer lost prints
 * `{"landed_without_answer": <code>}`, the details the session path records for the same case,
 * and exits 0: the result is stored, and a results token reads nothing back. A write that may
 * have reached Dispatch while no answer says whether it stored the result (`writeOutcomeUnknown`)
 * prints `{"write_outcome_unknown": <code>}` and exits 1, as the write is not confirmed: the
 * result may be stored, and a second run is safe, since Dispatch keeps each result. A refusal of
 * the airlock proxy before the write left it prints `{"airlock_refused": {"status": <status>,
 * "code": <code>, "said": <line>}}` (`airlockRefused`) and exits 1, so a program reads its status
 * and its code and never its words: a tunnel it refused at the CONNECT
 * (`AirlockTunnelRefusedError`), with the tunnel's status and the answer's `Cipher-Proxy-Code`,
 * null where it named none, and an answer it gave itself inside an open connection
 * (`Cipher-Proxy-Forwarded: false`, `AirlockRefusedError`), with its status and its
 * `Cipher-Proxy-Code`, `HTTP_<status>` where it named none. `said`
 * is the line a person reads, saying that nothing reached Dispatch: `AIRLOCK_TUNNEL_REFUSED: …`
 * with the tunnel's status, or the answer's code and its words as the client's excerpt quotes
 * them. A 5xx of either is asked again within the bound first, as a connection that never opened
 * is. An answer the proxy gave itself after the write may have left it
 * (`Cipher-Proxy-Forwarded: unknown`) is asked again under the same key, as a reset is, and ends
 * `{"write_outcome_unknown": <code>}` with exit 1 if no answer settles it. A call Dispatch's check
 * of the run's token turns away before anything is stored (`notNow`) is asked again inside the
 * call's one bound (`ResultBound`), and ends with the last such answer, its code named, and exit
 * 1. No credential reaches what it prints: the proxy's and Dispatch's words name none, and the
 * placeholder is named by its variable.
 *
 * What it prints goes into a GitHub Actions runner's log, which reads workflow commands from it,
 * so each text it did not write (an argument, a variable, an answer of the airlock proxy or of
 * Dispatch) is printed by runnerlog.Printable's rule (runner-log.ts): a problem of its arguments
 * as `printable` text, Dispatch's refusals and the airlock's `said` as a `printableLine`, and the
 * dry run, the stored result and each JSON line as `printableJson`. No value starts a line of its
 * own, and no line is a workflow command. The landed line holds no such text: its code is one of
 * the client's three constants.
 */
export async function jobResultCommand(
  parsed: Extract<ParsedCommand, { readonly kind: "call" }>,
  env: Readonly<Record<string, string>>,
  io: JobResultIo,
  print: (text: string) => void,
  refuse: (text: string, code: number, tool?: string) => number
): Promise<number> {
  const resolution = ownIdentityDispatch(env);
  const checked = await checkDispatchCall({
    tool: parsed.tool,
    args: parsed.args,
    cwd: io.cwd,
    env,
    serverUrls: resolution.enabled ? dispatchServerUrls(resolution) : [],
  });
  if (checked.problems.length > 0) {
    return refuse(
      new ToolInputError(parsed.tool, checked.problems.map(printable)).message,
      USAGE,
      parsed.tool
    );
  }
  if (parsed.dryRun) {
    print(printableJson(JSON.stringify(parsed.args, null, 2)));
    return OK;
  }
  if (!resolution.enabled) {
    return refuse(
      `dispatch: ${printable(resolution.error ?? resolution.notice)}`,
      USAGE,
      parsed.tool
    );
  }
  // One bound, one signal (`ResultBound`): the timeout made here is the write client's deadline,
  // and every wait below ends at it too. The client's asks again under the key stop `reserveMs`
  // before it, and the rounds below are read on the same monotonic clock the client keeps its asks
  // on.
  const bound = io.resultBound ?? RESULT_BOUND;
  const ended = AbortSignal.timeout(bound.totalMs);
  const lastRound = performance.now() + bound.totalMs - bound.reserveMs;
  const client = new DispatchClient(resolution.url, resolution.credential, io.fetchImpl ?? fetch, {
    signal: ended,
    deadlineMs: bound.totalMs,
    writeRetry: {
      ...DISPATCH_WRITE_RETRY,
      withinMs: Math.min(DISPATCH_WRITE_RETRY.withinMs, bound.totalMs - bound.reserveMs),
      silenceMs: JOB_WRITE_SILENCE_MS,
      inFlightWithinMs: bound.totalMs - bound.reserveMs,
      // Preserve the job's final reserve: a running write gets no extra run window.
      runWithinMs: 0,
    },
    userAgent: io.userAgent,
  });
  for (;;) {
    try {
      print(printableJson((await specCheckResultCommand(client, checked.args)).text));
      return OK;
    } catch (error) {
      // A write that landed with its answer lost is done. A program reads the job's output, so it
      // is the JSON of the session path's ledger entry, with no advice to read the result back.
      if (error instanceof DispatchWriteLandedError) {
        print(JSON.stringify({ landed_without_answer: error.code }));
        return OK;
      }
      // Only an attempt that may have reached a handler leaves the outcome unknown; an answer of
      // Dispatch's token check came before any handler ran (`tokenNotChecked`), and is below.
      if (writeOutcomeUnknown(error)) {
        return refuse(
          printableJson(JSON.stringify({ write_outcome_unknown: outcomeCode(error) })),
          REFUSED,
          parsed.tool
        );
      }
      // The airlock proxy refused the tunnel, or answered the request itself: nothing reached
      // Dispatch, and its line says so, with the status and the code a program reads. Its words
      // come from outside this command.
      if (error instanceof AirlockTunnelRefusedError) {
        return refuse(
          airlockRefused(error.status, error.proxyCode, `${error.code}: ${error.message}`),
          REFUSED,
          parsed.tool
        );
      }
      if (error instanceof AirlockRefusedError) {
        return refuse(
          airlockRefused(
            error.status,
            error.code,
            `${error.code}: ${error.body}; nothing was stored`
          ),
          REFUSED,
          parsed.tool
        );
      }
      // One job writes a result for each of its checks, so it meets Dispatch's limit of one
      // address with no fault of its own: a call turned away before anything was stored is sent
      // again after the answer's wait, while the next round starts before the bound's last
      // `reserveMs`. Past that, it ends with the last answer, which names its code.
      const turnedAway = notNow(error);
      if (turnedAway !== undefined) {
        if (
          performance.now() + turnedAway.waitMs <= lastRound &&
          (await sleep(turnedAway.waitMs, ended).then(
            () => true,
            () => false
          ))
        ) {
          continue;
        }
        return refuse(
          printableLine(
            `${turnedAway.why}, and the ${bound.totalMs / 1_000} s this command may take leave no time to ask again: ${messageFor(error)}`
          ),
          REFUSED,
          parsed.tool
        );
      }
      return refuse(printableLine(messageFor(error)), REFUSED, parsed.tool);
    }
  }
}

/**
 * Why a call of `jobResultCommand` was turned away before anything was stored, so it may be sent
 * again, and how long to wait first; undefined for every other failure. One answer says so:
 * Dispatch's check of the job's token, which answered before any handler ran (`tokenNotChecked`:
 * for a broker's placeholder, its 429 of a spent bucket and its 503 for a broker that answered
 * nothing; for the job's own GitHub Actions token, its 503 for an issuer whose discovery document
 * or key set it could not read). The airlock proxy puts the run's token into a broker-proxied
 * write, so concurrent jobs using that proxy share the bucket of the broker pod's address. Jobs
 * presenting their own GitHub Actions token post directly. An answer of the write itself is never
 * one: a refusal is final, and a write that may have stored is `writeOutcomeUnknown`'s.
 */
function notNow(error: unknown): { readonly why: string; readonly waitMs: number } | undefined {
  if (tokenNotChecked(error)) {
    return {
      why: "Dispatch's check of the job's token turned the write away",
      waitMs: error.retryAfterMs ?? NOT_NOW_STEP_MS,
    };
  }
  return undefined;
}

/** The wait `jobResultCommand` takes where an answer that says "not now" names none. */
const NOT_NOW_STEP_MS = 1_000;

/** The time a last attempt's answer gets beyond the slowest answer Dispatch gives before a
 *  handler runs: the round trip, and Dispatch's own work before the check. */
const RESERVE_MARGIN_MS = 2_000;

/** How long Dispatch's check of a broker token waits for the broker before it answers
 *  `503 BROKER_UNAVAILABLE`, with no handler run: `introspectTimeout`,
 *  packages/envoy/internal/ciphertoken/introspect.go, which a test holds this copy to. */
export const DISPATCH_TOKEN_CHECK_WAIT_MS = 5_000;
/** How long Dispatch's verifier of a GitHub Actions token waits for GitHub's discovery document
 *  before it answers `503 ACTIONS_ISSUER_UNAVAILABLE`, with no handler run:
 *  `discoveryAttemptTimeout`, packages/envoy/internal/oidc/discovery.go, which a test holds this
 *  copy to. */
export const DISPATCH_ACTIONS_DISCOVERY_WAIT_MS = 10_000;
/** How long that verifier then waits for GitHub's key set before it answers the same:
 *  `DefaultKeysFetchTimeout`, packages/envoy/internal/oidc/keys.go, which a test holds this copy
 *  to. */
export const DISPATCH_ACTIONS_KEYS_WAIT_MS = 10_000;
/**
 * The slowest answer Dispatch gives before any handler runs, an answer that judged no token
 * (`tokenNotChecked`). For the job's own GitHub Actions token, one request can wait out the
 * verifier's read of GitHub's discovery document and then its read of the key set
 * (`LazyVerifier.VerifyClaims`, packages/envoy/internal/oidc/discovery.go, then `Keys.Key`,
 * keys.go), since Dispatch puts no deadline of its own on either: 20 s. For a broker's
 * placeholder, its check waits on the broker: 5 s.
 */
const SLOWEST_UNCHECKED_ANSWER_MS = Math.max(
  DISPATCH_TOKEN_CHECK_WAIT_MS,
  DISPATCH_ACTIONS_DISCOVERY_WAIT_MS + DISPATCH_ACTIONS_KEYS_WAIT_MS
);
/**
 * How long an attempt of the job's write may go with no answer begun before the write client cuts
 * it as silent, and counts it as one that may have reached a handler: past the slowest answer
 * Dispatch gives before any handler runs, so that answer is read as the "not checked" it is, and
 * never less than the client's own silence.
 */
export const JOB_WRITE_SILENCE_MS = Math.max(
  DISPATCH_WRITE_RETRY.silenceMs,
  SLOWEST_UNCHECKED_ANSWER_MS + RESERVE_MARGIN_MS
);
/**
 * `SPEC_CHECK_RESULT_BOUND_MS` (60 s) in all.
 * The reserve must be greater than the slowest answer Dispatch gives before any handler runs
 * (`SLOWEST_UNCHECKED_ANSWER_MS`): a last ask sent at the edge of a reserve no longer than that
 * answer can be answered "not checked" only after the bound, which then ends it as an attempt
 * that may have reached a handler, though none ran. So it is that answer and a margin, 22 s.
 */
const RESULT_BOUND: ResultBound = {
  totalMs: SPEC_CHECK_RESULT_BOUND_MS,
  reserveMs: SLOWEST_UNCHECKED_ANSWER_MS + RESERVE_MARGIN_MS,
};

/**
 * The one bound of a CI job's `dispatch result --project` (`jobResultCommand`). The whole call
 * ends `totalMs` after it starts: one timeout, made where the call starts, is the signal every
 * await of it runs under — each write with the asks the write client makes again under its key,
 * and each wait after an answer that says "not now" (`notNow`) — since the write client takes that
 * signal as its deadline. No round starts, and the write client asks nothing again, in its last
 * `reserveMs`, the time a last attempt has to be answered before the bound ends it. A job's step
 * of many checks still ends, and the wait of one call stays far below a job's timeout.
 */
export interface ResultBound {
  readonly totalMs: number;
  readonly reserveMs: number;
}
