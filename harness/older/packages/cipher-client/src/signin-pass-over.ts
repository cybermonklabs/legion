import { holdUrlUserinfo } from "@legion/contracts/held-secrets";
import { errorClass } from "@legion/contracts/log-text";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { answerText } from "./answer-text";
import { sessionProof } from "./dpop";
import { SettingError } from "./error-text";
import { personNamed, type SignInFlow, type SignInRecord, signInNamed } from "./signins";
import { BrokerTradeFailedError } from "./token-errors";

export const ENROLLMENT_SELF_PATH = "/v1/enrollments/self";

const ENROLLMENT_ENDED_CODE = "ENROLLMENT_NOT_LIVE";

const PROOF_INVALID_CODE = "PROOF_INVALID";
const ENROLLMENT_ENDED_PHRASE = "not live";

const BROKER_CODE = /^[A-Z][A-Z0-9_]{0,63}$/;

export const ENROLLMENT_CHECK_MS = 15_000;

export function unrenewable(
  record: Pick<SignInRecord, "client_id">,
  flow: SignInFlow | undefined
): boolean {
  return flow === undefined || (record.client_id !== "" && record.client_id !== flow.clientId);
}

export async function enrollmentEnded(
  brokerUrl: string,
  record: Pick<SignInRecord, "person" | "box_key" | "enrollment_id">,
  fetchImpl: typeof fetch = fetch,
  signal?: AbortSignal
): Promise<boolean> {
  if (record.enrollment_id === "") return true;
  const url = withoutTrailingSlashes(holdUrlUserinfo(brokerUrl)) + ENROLLMENT_SELF_PATH;
  const check = `ask the broker whether ${signInNamed(record.person)} holds a live enrollment, since this machine cannot renew it (GET ${ENROLLMENT_SELF_PATH})`;
  const proof = sessionProof(
    record.box_key,
    `${personNamed(record.person)}'s box key`,
    record.enrollment_id,
    "GET",
    url,
    SettingError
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
