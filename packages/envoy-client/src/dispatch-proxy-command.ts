import { resolve } from "node:path";

/**
 * The surface of `dispatch proxy --socket <path> -- <command>`, a command of the `dispatch`
 * command line that no Dispatch tool spec defines: its name, the sentence `dispatch --help` lists,
 * its help, its exit line and the parse of its own arguments. The proxy itself is
 * `dispatch-proxy.ts`.
 *
 * This module imports nothing that imports `@legion/cipher-client`: the docs generator's program
 * is `dispatch-command.ts`'s, which imports this module and holds no cipher-client source
 * (the docs generator compiles it with envoy-client's sources).
 */

/** The proxy's command word. */
export const PROXY_COMMAND = "proxy";

/** What `dispatch --help` lists for the proxy. */
export const PROXY_SENTENCE =
  "Run a command with a proxy on a Unix socket. With this session's credentials, the proxy forwards " +
  "Dispatch reads and issue comment posts. For a comment post, the command must supply a nonempty " +
  "Idempotency-Key header.";

/** The longest path a unix socket address holds (`sun_path` less its terminating NUL). */
export const SOCKET_PATH_MAX_BYTES = 107;

/**
 * The line the proxy ends every run with on standard error, a start failure included, in its fixed
 * form: `requests` sent to Dispatch, the one resend after `BROKER_TOKEN_NOT_ACTIVE` counted;
 * `trades` that gave a token, the first one included; and `renewed`, those of them that followed
 * a `BROKER_TOKEN_NOT_ACTIVE` answer. The plural is fixed, so a reader matches one form.
 */
export function proxyExitLine(requests: number, trades: number, renewed: number): string {
  return `dispatch proxy: ${requests} requests, ${trades} trades, ${renewed} after BROKER_TOKEN_NOT_ACTIVE`;
}

/** What `dispatch proxy --help` prints. */
export function proxyHelp(): string {
  return [
    "Usage: dispatch proxy --socket <path> [--dry-run] -- <command> [<argument>...]",
    "",
    PROXY_SENTENCE,
    "",
    "Run the proxy in an agent session with DISPATCH_TOKEN_BROKER=1.",
    "It uses the session's Dispatch server and broker token. The child needs no credential.",
    "The proxy adds a fresh proof to each request and forwards the path and query to Dispatch.",
    "The proxy loads a token before starting the command.",
    "For a token it trades for at the broker, renewal is due halfway from receipt to expiry.",
    "If renewal fails temporarily, the proxy can use the unexpired token.",
    "With AGENT_SECRETS_MACHINE_IDENTITY=token-file, the proxy reads a local token file instead of trading.",
    "After 401 BROKER_TOKEN_NOT_ACTIVE, the proxy gets credentials again and resends once if that succeeds.",
    "The token file may still hold the same token on retry.",
    "",
    "Requests the proxy forwards:",
    "  GET /api/...                         any path starting with /api/",
    "  GET /metrics                         with or without a query",
    "  POST /api/v1/issues/<key>/comments   include an Idempotency-Key header",
    "To retry before 24 hours have passed since the first request, use the same request, login and Idempotency-Key.",
    "At 24 hours or later, check for the comment before posting again.",
    "For other writes, use the dispatch command named in the refusal.",
    "For a write under /api/v1 with no named command, use dispatch api --method.",
    "",
    "Use a new socket path, such as one in a directory from mktemp -d.",
    "The proxy refuses any existing path, including a socket left by a killed proxy.",
    "The proxy listens on the Unix socket with mode 0600 instead of opening a TCP port.",
    "",
    "Connect to DISPATCH_PROXY_SOCKET from the child. Send a path and optional query.",
    '  curl --unix-socket "$DISPATCH_PROXY_SOCKET" http://dispatch/api/v1/issues',
    "For a Python example, see https://cybermonklabs.github.io/legion/dispatch/for-agents/#the-proxy",
    "",
    "Read Dispatch's status, headers and body from the socket. The proxy returns redirects as responses.",
    "If Dispatch sends both Transfer-Encoding and Content-Length, the proxy removes Content-Length.",
    "Read the JSON code and error for a proxy refusal. Codes that start with PROXY_ come from the proxy.",
    "  400 PROXY_TARGET_REFUSED        Use a path, not a request target that names a host.",
    "  405 PROXY_METHOD_REFUSED        Use an allowed method and path. Supply a key for a comment POST.",
    "                                  Use the route's path without dot segments, even percent-encoded ones.",
    "                                  Omit fragments and control characters in the target.",
    "                                  Omit backslashes and percent-encoded slashes or backslashes in the path.",
    "  502 PROXY_TRADE_REFUSED         The proxy could not prepare credentials. Read the error in the response.",
    "  502 PROXY_DISPATCH_UNREACHABLE  The proxy did not receive a response from Dispatch.",
    "",
    "Flags:",
    "  --socket <path>",
    "      Set the socket path with --socket <path> or --socket=<path>.",
    "      The absolute path must fit in 107 bytes.",
    "  --dry-run",
    "      Check arguments and settings. Print the server, session and socket.",
    "      The proxy does not trade for a token, open the socket or run the command.",
    "  --help",
    "Put the command and all its arguments after --.",
    "",
    "Exit status:",
    "  After the command starts, the proxy returns its exit status, including status 2.",
    "  If a signal stops the command or interrupts startup, the status is 128 plus the signal number.",
    "  If the command is missing, the status is 127. If the proxy cannot run it, the status is 126.",
    "  If usage or startup fails, the proxy prints the cause on standard error and exits 2.",
    "",
    "The proxy forwards SIGTERM, SIGINT and SIGHUP to the command.",
    "It removes its socket after the command ends. A run ends with this line on standard error:",
    "  dispatch proxy: <n> requests, <m> trades, <r> after BROKER_TOKEN_NOT_ACTIVE",
    "n counts requests Dispatch answered, including a resend. m counts distinct tokens received.",
    "r counts resends after BROKER_TOKEN_NOT_ACTIVE that use a new token and receive a response.",
    "Help, dry runs and argument errors omit this line.",
    "",
    'Example: dispatch proxy --socket "$(mktemp -d)/d.sock" -- python3 work-cost.py',
    "",
  ].join("\n");
}

/** `dispatch proxy`'s arguments, as `parseProxyArgv` reads them. */
export type ParsedProxyArgv =
  | { readonly kind: "help" }
  | { readonly kind: "refused"; readonly problem: string }
  | {
      readonly kind: "run";
      /** The socket's path, made absolute against the working directory, so the command finds
       *  it in `DISPATCH_PROXY_SOCKET` wherever it changes directory to. */
      readonly socket: string;
      readonly dryRun: boolean;
      /** The command and its arguments: every word after `--`. */
      readonly command: readonly string[];
    };

/**
 * Parses the words after `proxy`: `--socket <path>` or `--socket=<path>` once, `--dry-run`,
 * `--help`, then `--` and at least one word, which is the command. Any other word before `--`, a
 * second `--socket`, a path over {@link SOCKET_PATH_MAX_BYTES} bytes once resolved against `cwd`,
 * and no command are refused. `--help` before `--` prints the help whatever else is given.
 */
export function parseProxyArgv(rest: readonly string[], cwd: string): ParsedProxyArgv {
  const separator = rest.indexOf("--");
  const own = separator === -1 ? rest : rest.slice(0, separator);
  if (own.includes("--help")) return { kind: "help" };
  let socket: string | undefined;
  let dryRun = false;
  for (let at = 0; at < own.length; at += 1) {
    const word = own[at] ?? "";
    if (word === "--dry-run") {
      dryRun = true;
      continue;
    }
    if (word !== "--socket" && !word.startsWith("--socket=")) {
      return {
        kind: "refused",
        problem:
          separator === -1
            ? `${JSON.stringify(word)} is no flag of dispatch proxy, and the command goes after --.`
            : `${JSON.stringify(word)} is no flag of dispatch proxy.`,
      };
    }
    if (socket !== undefined) return { kind: "refused", problem: "--socket is given twice." };
    let value: string | undefined;
    if (word === "--socket") {
      at += 1;
      value = own[at];
    } else {
      value = word.slice("--socket=".length);
    }
    if (value === undefined || value === "" || value.startsWith("-")) {
      return { kind: "refused", problem: "--socket takes the path of the socket to listen on." };
    }
    socket = value;
  }
  if (socket === undefined) {
    return { kind: "refused", problem: "--socket <path> is missing." };
  }
  const command = separator === -1 ? [] : rest.slice(separator + 1);
  if (command.length === 0) {
    return {
      kind: "refused",
      problem: "No command is given: write it after --, as -- <command> [<argument>...].",
    };
  }
  const path = resolve(cwd, socket);
  const bytes = Buffer.byteLength(path);
  if (bytes > SOCKET_PATH_MAX_BYTES) {
    return {
      kind: "refused",
      problem: `The socket path ${JSON.stringify(path)} is ${bytes} bytes, over the ${SOCKET_PATH_MAX_BYTES} a unix socket path holds. Give a shorter path, such as one in a new directory of mktemp -d.`,
    };
  }
  return { kind: "run", socket: path, dryRun, command };
}
