import type { GivenUpSend, SendEnd, SendTarget } from "./session-mail";

const REFUSED: Readonly<Record<string, string>> = {
  sender: "Envoy does not take this sender",
  not_allowed: "this session has no right to send there",
  project: "this session has no right to that project",
  target: "no agent, role or team has that address",
  message: "Envoy takes no message of that form",
  too_large: "it is too large",
  outside_grant: "the message servers give this session no right to send there",
  role_service: "the service that delivers to roles refused it",
  full: "too many messages of this session wait for Envoy already",
  closing: "this session is stopping",
};

const WAITS: Readonly<Record<string, string>> = {
  unavailable: "Envoy cannot be reached",
  stream_full: "Envoy has no room for messages",
};

export const waitText = (reason: string): string =>
  WAITS[reason] ?? `Envoy did not confirm it (${reason})`;

export const refusalText = ({
  reason,
  detail,
}: {
  readonly reason: string;
  readonly detail?: string;
}) =>
  `${REFUSED[reason] ?? `Envoy refused it (${reason})`}${detail === undefined ? "" : `: ${detail.replace(/^session send: \w+: /, "")}`}`;

export const ASK_FIRST = "Ask the recipient before you send it again.";

export const givenUpText = ({ may_be_stored, reason }: GivenUpSend): string =>
  `${may_be_stored === true ? "may or may not have been sent" : "was not sent"}: ${waitText(reason)}`;

export const doubtfulRefusalText = (
  refused: Extract<SendEnd, { readonly outcome: "refused" }>
): string =>
  `may or may not have been sent: a first try had no answer, and a later one was refused: ${refusalText(refused)}. ${ASK_FIRST}`;

export function sendTargetText(to: SendTarget): string {
  switch (to.kind) {
    case "agent":
      return to.session;
    case "team":
      return to.topic;
    case "role":
      return `the role ${to.role}`;
  }
}

export function lostSendText(
  end: SendEnd,
  to: SendTarget,
  subagent: string | undefined
): string | undefined {
  const whose =
    subagent === undefined ? "Your message" : `The message of your subagent ${subagent}`;
  const message = `${whose} ${end.id} to ${sendTargetText(to)}`;
  switch (end.outcome) {
    case "stored":
      return undefined;
    case "refused":
      return end.may_be_stored === true
        ? `${message} ${doubtfulRefusalText(end)}`
        : `${message} was not sent: ${refusalText(end)}. Nobody gets it.`;
    case "given-up":
      return `${message} ${givenUpText(end)}, and this session stopped trying. ${end.may_be_stored === true ? ASK_FIRST : "Nobody gets it."}`;
  }
}
