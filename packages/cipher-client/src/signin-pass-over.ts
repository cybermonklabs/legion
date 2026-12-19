// packages/cipher-client/src/signin-pass-over.ts
//
// Whether the broker client passes over a person's sign-in on this machine and trades the
// machine instead, by the rule Go's `agent-secrets` chain keeps (`signInPassedOver`,
// packages/envoy/cmd/cipher/chain.go, dispatch://INFRA-5288 R2): a sign-in this machine cannot
// renew, that holds no live enrollment, serves nobody. Without it, a box where a person once ran
// `agent-secrets login` and that configures no sign-in client refuses every session's trade,
// though the machine's own identity would serve (dispatch://INFRA-9250).

import { holdUrlUserinfo } from "@legion/contracts/held-secrets";
import { errorClass } from "@legion/contracts/log-text";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { answerText } from "./answer-text";
import { sessionProof } from "./dpop";
import {
  SIGNIN_CLIENT_ID_VAR,
  SIGNIN_CLIENT_SECRET_FILE_VAR,
  type SignInFlow,
  type SignInRecord,
} from "./signins";

/** The route that answers whether the enrollment a session proof names is live (Go's
 *  `signInPassedOver` asks it), registering nothing. */
export const ENROLLMENT_SELF_PATH = "/v1/enrollments/self";

/** The broker's answer to a proof naming an enrollment it no longer holds, on its renew route
 *  (Go's `enrollmentEndedCode`). */
export const ENROLLMENT_ENDED_CODE = "ENROLLMENT_NOT_LIVE";

/** Every other session route says this code with {@link ENROLLMENT_ENDED_PHRASE} in its text for
 *  the same answer (Go's `terminalRenewal.LegacyCode` and `LegacyMessage`). */
const PROOF_INVALID_CODE = "PROOF_INVALID";
const ENROLLMENT_ENDED_PHRASE = "not live";

/**
 * Why this machine cannot renew `record`'s sign-in, as Go's `signInRenewal` decides it: it
 * configures no sign-in client, or another client than the one the person signed in with.
 * Undefined where `flow` can renew it.
 */
export function unrenewable(
  record: Pick<SignInRecord, "client_id">,
  flow: SignInFlow | undefined
): string | undefined {
  if (flow === undefined) {
    return `no sign-in client is set (${SIGNIN_CLIENT_ID_VAR} and ${SIGNIN_CLIENT_SECRET_FILE_VAR})`;
  }
  if (record.client_id !== "" && record.client_id !== flow.clientId) {
    return `it was made with the sign-in client ${record.client_id}, and this machine has ${flow.clientId}`;
  }
  return undefined;
}

/**
 * Whether `record`'s sign-in holds no live enrollment: its record names none, which asks the
 * broker nothing, or the broker at `brokerUrl` answers {@link ENROLLMENT_SELF_PATH}, asked with a
 * session proof of that enrollment signed with the sign-in's box key, that the enrollment is not
 * live. A 2xx answer is a live enrollment (false). Any other answer, or no answer, is thrown,
 * naming this check, its status and the broker's code and never its text: the check could not
 * say, and a session must not act as the machine where a person may still be signed in to act.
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
  let answer: Response;
  try {
    answer = await fetchImpl(url, {
      method: "GET",
      headers: { Proof: proof },
      redirect: "manual",
      ...(signal === undefined ? {} : { signal }),
    });
  } catch (error) {
    throw new Error(`${check}: ${errorClass(error)}`);
  }
  if (answer.status >= 200 && answer.status <= 299) {
    await answer.body?.cancel().catch(() => undefined);
    return false;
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
  } catch {
    // A body that is no envelope names no code, and is refused below by its status alone.
  }
  if (
    code === ENROLLMENT_ENDED_CODE ||
    (code === PROOF_INVALID_CODE && said.includes(ENROLLMENT_ENDED_PHRASE))
  ) {
    return true;
  }
  throw new Error(`${check}: HTTP ${answer.status}${code === "" ? "" : ` ${code}`}`);
}
