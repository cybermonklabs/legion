// packages/cipher-client/src/signin-pass-over.ts
//
// Whether the broker client passes over a person's sign-in on this machine and trades the
// machine instead, by the rule Go's `agent-secrets` chain keeps (`signInPassedOver`,
// packages/envoy/cmd/cipher/chain.go): a sign-in this machine cannot renew, that holds no live
// enrollment, serves nobody.

import { holdUrlUserinfo } from "@legion/contracts/held-secrets";
import { errorClass } from "@legion/contracts/log-text";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { answerText } from "./answer-text";
import { sessionProof } from "./dpop";
import type { SignInFlow, SignInRecord } from "./signins";
import { BrokerTradeFailedError } from "./token-errors";

/** The route that answers whether the enrollment a session proof names is live (Go's
 *  `signInPassedOver` asks it), registering nothing. */
export const ENROLLMENT_SELF_PATH = "/v1/enrollments/self";

/** The broker's answer to a proof naming an enrollment it no longer holds, on its renew route
 *  (Go's `enrollmentEndedCode`). */
const ENROLLMENT_ENDED_CODE = "ENROLLMENT_NOT_LIVE";

/** Every other session route, this one among them, says this code with
 *  {@link ENROLLMENT_ENDED_PHRASE} in its text for the same answer (Go's
 *  `terminalRenewal.LegacyCode` and `LegacyMessage`). */
const PROOF_INVALID_CODE = "PROOF_INVALID";
const ENROLLMENT_ENDED_PHRASE = "not live";

/** A code a refusal prints: one word of the broker's own form. Any other value is a peer's text,
 *  which could be a forged line or a credential, and is left out. */
const BROKER_CODE = /^[A-Z][A-Z0-9_]{0,63}$/;

/** How long the check waits for the broker: as long as any other single broker request of this
 *  client (a device login's, half a trade attempt), and inside the 20 s a session hook such as
 *  claude-envoy's open-asks is given, which builds this client. */
export const ENROLLMENT_CHECK_MS = 15_000;

/**
 * Whether this machine cannot renew `record`'s sign-in, as Go's `signInRenewal` decides it: it
 * configures no sign-in client, or another client than the one the person signed in with.
 */
export function unrenewable(
  record: Pick<SignInRecord, "client_id">,
  flow: SignInFlow | undefined
): boolean {
  return flow === undefined || (record.client_id !== "" && record.client_id !== flow.clientId);
}

/**
 * Whether `record`'s sign-in holds no live enrollment: its record names none, which asks the
 * broker nothing, or the broker at `brokerUrl` answers {@link ENROLLMENT_SELF_PATH}, asked with a
 * session proof of that enrollment signed with the sign-in's box key, that the enrollment is not
 * live. A 2xx answer is a live enrollment (false). Any other answer, a redirect among them (Go's
 * client reads none as the broker's), or no answer within {@link ENROLLMENT_CHECK_MS} or before
 * `signal` stops it, is thrown, naming this check, its status and the broker's code and never its
 * text: the check could not say, and a session must not act as the machine where a person may
 * still be signed in to act.
 */
export async function enrollmentEnded(
  brokerUrl: string,
  record: Pick<SignInRecord, "person" | "box_key" | "enrollment_id">,
  fetchImpl: typeof fetch = fetch,
  signal?: AbortSignal
): Promise<boolean> {
  if (record.enrollment_id === "") return true;
  const url = withoutTrailingSlashes(holdUrlUserinfo(brokerUrl)) + ENROLLMENT_SELF_PATH;
  const check = `ask the broker whether ${record.person}'s sign-in holds a live enrollment, since this machine cannot renew it (GET ${ENROLLMENT_SELF_PATH})`;
  const proof = sessionProof(
    record.box_key,
    `${record.person}'s box key`,
    record.enrollment_id,
    "GET",
    url
  );
  const signals = [AbortSignal.timeout(ENROLLMENT_CHECK_MS), signal].filter(
    (one) => one !== undefined
  );
  const deadline = AbortSignal.any(signals);
  let answer: Response;
  try {
    answer = await fetchImpl(url, {
      method: "GET",
      headers: { Proof: proof },
      redirect: "manual",
      signal: deadline,
    });
  } catch (error) {
    throw new BrokerTradeFailedError(`${check}: ${errorClass(error)}`);
  }
  if (answer.status >= 200 && answer.status <= 299) {
    await answer.body?.cancel().catch(() => undefined);
    return false;
  }
  if (answer.status >= 300 && answer.status <= 399) {
    await answer.body?.cancel().catch(() => undefined);
    throw new BrokerTradeFailedError(
      `${check}: HTTP ${answer.status}, a redirect, which this check does not follow`
    );
  }
  let code = "";
  let said = "";
  try {
    const body: unknown = JSON.parse(await answerText(answer));
    if (typeof body === "object" && body !== null) {
      const { code: named, error } = body as { code?: unknown; error?: unknown };
      if (typeof named === "string") code = named;
      if (typeof error === "string") said = error;
    }
  } catch (error) {
    // A body the deadline cut off is no answer, and says so; any other body that is no envelope
    // names no code, and is refused below by its status alone.
    if (deadline.aborted) throw new BrokerTradeFailedError(`${check}: ${errorClass(error)}`);
  }
  if (
    code === ENROLLMENT_ENDED_CODE ||
    (code === PROOF_INVALID_CODE && said.includes(ENROLLMENT_ENDED_PHRASE))
  ) {
    return true;
  }
  throw new BrokerTradeFailedError(
    `${check}: HTTP ${answer.status}${BROKER_CODE.test(code) ? ` ${code}` : ""}`
  );
}
