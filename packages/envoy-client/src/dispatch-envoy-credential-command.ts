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
  "Print the authentication headers for one request to the Envoy listener.";

/** Its exit when this machine has no Envoy credential at all: no bearer and no broker route. */
export const NO_CREDENTIAL = 3;

/** What `dispatch envoy-credential --help` prints. */
export function envoyCredentialHelp(): string {
  return [
    "Usage: dispatch envoy-credential --method <method> --url <url> [--session <id>]",
    "",
    ENVOY_CREDENTIAL_SENTENCE,
    "",
    "Run this command for each request. Save its output to a private file and pass it to curl with -H @<file>.",
    "Each line has the form Name: value. For a broker token, the output includes Authorization and DPoP headers.",
    "The DPoP proof is valid for the given method and URL.",
    "",
    "Flags:",
    "  --method <method>",
    "      Give the request method, such as GET or POST.",
    "  --url <url>",
    "      Give the full request URL. Match the configured Envoy listener's origin (scheme, host and port).",
    "  --session <id>",
    "      Give the session ID the request acts for, such as source_session when sending a message.",
    "      Omit it if the request acts for no session.",
    "",
    "The command uses Envoy's shell settings. Set ENVOY_CONFIG_FILE to select an envoy.json file.",
    "ENVOY_URL overrides envoy.url for the listener address.",
    "Bearer lookup order: ENVOY_TOKEN_FILE, ENVOY_TOKEN, then envoy.token for the configured listener.",
    "AGENT_SECRETS_MACHINE_IDENTITY=token-file skips bearer lookup.",
    "Without a bearer, the command uses the secrets broker if it can use the machine identity or a person's sign-in.",
    "No Dispatch host or session is required.",
    "",
    "Exit codes:",
    "  0  The command printed the headers.",
    "  1  The command could not mint a credential. Read the error on standard error.",
    `  ${NO_CREDENTIAL}  No bearer or broker route is available. Standard output is empty. Read the reason on standard error.`,
    "  2  Invalid arguments, Envoy is off, or the request URL has a different origin from the listener.",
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
