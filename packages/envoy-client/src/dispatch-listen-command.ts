export const LISTEN_COMMAND = "listen";

export const LISTEN_SENTENCE =
  "Receive this session's messages from Envoy with an agent token, on a machine outside Dispatch's network.";

export function listenHelp(): string {
  return [
    "Usage: dispatch listen --server <wss://host/path> [--follow <topic>]... [--until-message]",
    "",
    LISTEN_SENTENCE,
    "",
    "Run it in the background for as long as the session works. It prints each message on standard output,",
    "and what it does and why it stops on standard error.",
    "It only receives. To answer, use the other dispatch commands, such as the one that a message names.",
    "",
    "It uses the session's Dispatch address and agent token (DISPATCH_URL, DISPATCH_TOKEN or DISPATCH_TOKEN_FILE,",
    "or the session's envoy.json). Dispatch gives it a short-lived token for Envoy, and the command asks for the",
    "next one by itself. The agent token goes to Dispatch alone, never to Envoy.",
    "",
    "Flags:",
    "  --server <wss://host/path>",
    "      The address of Envoy's message servers. The person who runs Dispatch gives it to you.",
    "  --follow <topic>",
    "      Also receive what is published under this topic, such as notifications.dispatch.issue.ACME.ACME-12.>",
    "      for each event of issue ACME-12. Repeat the flag for more topics.",
    "      The session follows the topics of its newest start, and no others.",
    "      Messages to the session itself, such as a mention, need no flag.",
    "  --until-message",
    "      Stop with status 0 once one or more messages are printed. Use it where the agent wakes only when",
    "      a background command ends, and start the command again after each stop. Envoy keeps messages for",
    "      three days, so none is lost in between.",
    "  --help",
    "",
    "A message from a person reaches the agent as an Aside: the agent reads it at its next step.",
    "The command records what it has printed in the session's state directory, so a new start prints no message twice.",
    "Keep that directory: the session's key is in it too, and without the key Dispatch refuses the session for some minutes.",
    "One session has one such command at a time.",
    "",
    "Exit codes:",
    "  0  A message came, with --until-message.",
    "  1  Dispatch refused the session for good. The reason is on standard error. A new start gives the same answer",
    "     until the reason is gone.",
    "  2  Invalid arguments or settings, or this session has such a command already.",
    "  128 plus the number of the signal that stopped it.",
    "",
    "Example: dispatch listen --server wss://envoy.example.com/v1/ --until-message",
    "",
  ].join("\n");
}

export type ParsedListenArgv =
  | { readonly kind: "help" }
  | { readonly kind: "refused"; readonly problem: string }
  | {
      readonly kind: "run";
      readonly server: string;
      readonly follow: readonly string[];
      readonly untilMessage: boolean;
    };

function serverProblem(server: string): string | undefined {
  const url = URL.canParse(server) ? new URL(server) : undefined;
  if (url?.protocol !== "wss:" || url.hostname === "")
    return "--server takes an encrypted WebSocket address, such as wss://envoy.example.com/v1/.";
  return url.username !== "" || url.password !== "" || url.search !== "" || url.hash !== ""
    ? "--server takes an address alone, without a user, a password, a query or a fragment."
    : undefined;
}

export function parseListenArgv(argv: readonly string[]): ParsedListenArgv {
  if (argv.includes("--help") || argv.includes("-h")) return { kind: "help" };
  const servers: string[] = [];
  const follow: string[] = [];
  let untilMessage = false;
  const words = [...argv];
  for (let word = words.shift(); word !== undefined; word = words.shift()) {
    if (word === "--until-message") {
      untilMessage = true;
      continue;
    }
    const [flag = "", inline] = word.split(/=(.*)/s, 2);
    if (flag !== "--server" && flag !== "--follow")
      return {
        kind: "refused",
        problem: `dispatch listen has no argument ${JSON.stringify(flag)}.`,
      };
    const value = (inline ?? words.shift() ?? "").trim();
    if (value === "" || value.startsWith("--"))
      return { kind: "refused", problem: `${flag} needs a value.` };
    (flag === "--server" ? servers : follow).push(value);
  }
  const [server, second] = servers;
  if (server === undefined) return { kind: "refused", problem: "--server is missing." };
  if (second !== undefined) return { kind: "refused", problem: "--server is given twice." };
  const problem = serverProblem(server);
  return problem === undefined
    ? { kind: "run", server, follow, untilMessage }
    : { kind: "refused", problem };
}
