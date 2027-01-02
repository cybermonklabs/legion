export const LISTEN_COMMAND = "listen";

export const LISTEN_SENTENCE =
  "Receive this session's messages from Envoy with an agent token, on a machine outside Dispatch's network.";

export function listenHelp(): string {
  return [
    "Usage: dispatch listen --server <wss://host/path> [--follow <topic>]...",
    "       dispatch listen --next",
    "",
    LISTEN_SENTENCE,
    "",
    "It has two parts. The first one is the listener: start it once, in the background, and let it run for as long",
    "as the conversation lasts. It takes each message as soon as it comes and keeps it in the session's state",
    "directory, where this machine's user alone can read it.",
    "The second one is --next: it prints the messages that the agent has not read, waits for one where there is none,",
    "and ends. Run it in the background too, read what it prints, and run it again.",
    "",
    "A message counts as taken in Dispatch once it is on this machine, also before the agent has read it. Each says",
    'under "at" when it was written, and --next says what time it is now.',
    "Both parts only receive. To answer, use the other dispatch commands, such as the one that a message names.",
    "",
    "The listener uses the session's Dispatch address and agent token (DISPATCH_URL, DISPATCH_TOKEN or",
    "DISPATCH_TOKEN_FILE, or the session's envoy.json). Dispatch gives it a short-lived token for Envoy, and it asks",
    "for the next one by itself. The agent token goes to Dispatch alone, never to Envoy.",
    "",
    "Flags:",
    "  --server <wss://host/path>",
    "      The address of Envoy's message servers. The person who runs Dispatch gives it to you.",
    "  --follow <topic>",
    "      Also receive what is published under this topic, such as notifications.dispatch.issue.ACME.ACME-12.>",
    "      for each event of issue ACME-12. Repeat the flag for more topics.",
    "      The session follows the topics of its newest start, and no others.",
    "      Messages to the session itself, such as a mention, need no flag.",
    "  --next",
    "      Print what is unread, or the next message once it comes. A message that is printed is deleted here.",
    "  --help",
    "",
    "A message from a person reaches the agent as an Aside: the agent reads it at its next step.",
    "While no listener runs, Envoy keeps messages for three days.",
    "Keep the session's state directory: its key is in it, and without the key Dispatch refuses the session for some",
    "minutes. One session has one listener and one --next at a time.",
    "",
    "Exit codes:",
    "  0  --next printed at least one message.",
    "  1  The listener: Dispatch refused the session for good. The reason is on standard error, and --next says it too.",
    "     A new start gives the same answer until the reason is gone.",
    "     --next: the message could not be printed, and it stays unread.",
    "  2  Invalid arguments or settings, or this session has such a command already.",
    "  3  --next found no listener, so no message can come. Standard error has the command that starts it again.",
    "  128 plus the number of the signal that stopped it.",
    "",
    "Example: dispatch listen --server wss://envoy.example.com/v1/",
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
    }
  | { readonly kind: "next" };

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
  if (argv.includes("--next"))
    return argv.length === 1
      ? { kind: "next" }
      : { kind: "refused", problem: "--next stands alone: the listener has the other settings." };
  const servers: string[] = [];
  const follow: string[] = [];
  const words = [...argv];
  for (let word = words.shift(); word !== undefined; word = words.shift()) {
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
  return problem === undefined ? { kind: "run", server, follow } : { kind: "refused", problem };
}
