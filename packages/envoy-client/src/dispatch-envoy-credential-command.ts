/**
 * The surface of `dispatch envoy-credential`, a command of the `dispatch` command line that no
 * Dispatch tool spec defines: its name, the sentence `dispatch --help` lists, its help and the
 * parse of its own arguments. The command itself is `dispatch-commands/envoy-credential.ts`.
 *
 * This module imports nothing that imports `@legion/cipher-client`: the docs generator's program
 * is `dispatch-command.ts`'s, which imports this module and holds no cipher-client source.
 */

/** The command word. */
export const ENVOY_CREDENTIAL_COMMAND = "envoy-credential";

/** What `dispatch --help` lists for the command: the first sentence of its help. */
export const ENVOY_CREDENTIAL_SENTENCE =
  "Prints the headers that authenticate one request to the Envoy listener, for a shell command that calls the listener with curl.";

/** Its exit when this machine has no Envoy credential at all: no bearer and no broker route. */
export const NO_CREDENTIAL = 3;

/** What `dispatch envoy-credential --help` prints. */
export function envoyCredentialHelp(): string {
  return [
    "Usage: dispatch envoy-credential --method <method> --url <url> [--session <id>]",
    "",
    ENVOY_CREDENTIAL_SENTENCE,
    "",
    "It resolves the credential as an Envoy plugin's session does: ENVOY_TOKEN_FILE, ENVOY_TOKEN or the envoy.json's envoy.token, else an access token the secrets broker trades this machine's identity, or a person's sign-in on it, for. It prints one header a line, as `Name: value`, for curl's `-H @<file>`: a broker token's `Authorization: DPoP` header and the `DPoP` proof bound to <method> and <url>, so each request needs its own run.",
    "",
    "Flags:",
    "  --method <method>",
    "      The request's method, such as GET or POST.",
    "  --url <url>",
    "      The request's whole URL. Its origin must be the listener the settings name (ENVOY_URL or envoy.url): no credential goes to another.",
    "  --session <id>",
    "      The session the request acts for, which a broker trade writes under: the session a send's source_session names. Omit it for a request that names none.",
    "",
    "It reads the envoy.json a script reads (ENVOY_CONFIG_FILE first) and the variables over it, and no Dispatch host or session.",
    "",
    `It exits 0 with the headers; ${NO_CREDENTIAL}, printing nothing on standard output and why on standard error, when this machine has no credential to present (no bearer and no broker route); 1 when it has one that could not be minted, such as a broker trade that failed; and 2 on a usage error, with Envoy off, or with a URL whose origin is not the listener's.`,
    "",
    "Example: dispatch envoy-credential --method POST --url http://127.0.0.1:9020/v1/messages/send",
    "",
  ].join("\n");
}

/** The flags `argv` sets, or the problem with them. */
export type ParsedEnvoyCredential =
  | { readonly kind: "help" }
  | {
      readonly kind: "credential";
      readonly method: string;
      readonly url: string;
      readonly session: string | undefined;
    }
  | { readonly kind: "refused"; readonly problem: string };

/** Reads `argv`, the words after `envoy-credential`. */
export function parseEnvoyCredentialArgv(argv: readonly string[]): ParsedEnvoyCredential {
  const values: { method?: string; url?: string; session?: string } = {};
  const flags = { "--method": "method", "--url": "url", "--session": "session" } as const;
  for (let at = 0; at < argv.length; at += 1) {
    const word = argv[at] as string;
    if (word === "--help" || word === "-h") return { kind: "help" };
    const [flag, inline] = word.includes("=") ? word.split(/=(.*)/s, 2) : [word, undefined];
    const field = flags[flag as keyof typeof flags];
    if (field === undefined) {
      return { kind: "refused", problem: `unknown argument ${JSON.stringify(word)}` };
    }
    let value = inline;
    if (value === undefined) {
      value = argv[at + 1];
      at += 1;
    }
    if (value === undefined || value.trim() === "") {
      return { kind: "refused", problem: `${flag} needs a value` };
    }
    // The URL is kept as given: the caller hands curl these very bytes, so the check reads them
    // and refuses whitespace rather than checking a trimmed copy.
    values[field] = field === "url" ? value : value.trim();
  }
  if (values.method === undefined) return { kind: "refused", problem: "--method is required" };
  if (values.url === undefined) return { kind: "refused", problem: "--url is required" };
  return {
    kind: "credential",
    method: values.method.toUpperCase(),
    url: values.url,
    session: values.session,
  };
}
