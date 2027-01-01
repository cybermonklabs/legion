import { shellQuote } from "@legion/envoy-client/shell-quote";
import { splitDatabaseUrl } from "./pg-url";

export interface HandOver {
  readonly baseUrl: string;
  readonly broadcastId: string;
  readonly plannerSessionId: string;
  readonly fakeEnvoy: string;
  readonly databaseUrl: string;
  readonly supplied: boolean;
  readonly ports: Readonly<Record<string, string>>;
  readonly env: Readonly<Record<string, string | undefined>>;
}

export function handOverMessage(handOver: HandOver): string {
  const { baseUrl, env, fakeEnvoy } = handOver;
  const database = handOver.supplied
    ? splitDatabaseUrl(handOver.databaseUrl)
    : { url: handOver.databaseUrl, password: undefined };
  const passwordLeftOut = database.password !== undefined;
  const switches = [
    "DISPATCH_E2E_AGENT_SECRETS_URL",
    "DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE",
  ].filter((variable) => env[variable] !== undefined);
  const harnessEnvironment = [
    `DATABASE_URL=${shellQuote(database.url)}`,
    ...(handOver.supplied && env.PGPORT ? [`PGPORT=${shellQuote(env.PGPORT)}`] : []),
    ...Object.entries(handOver.ports).map(([variable, port]) => `${variable}=${port}`),
    ...switches.map((variable) => `${variable}=${shellQuote(env[variable] ?? "")}`),
  ].join(" ");
  const receivingShellGuard = passwordLeftOut
    ? `sh -c ${shellQuote(
        // biome-ignore lint/suspicious/noTemplateCurlyInString: `${PGSERVICE+x}` is shell text for sh, which expands it to x when PGSERVICE is set, even to an empty value
        'if [ "${PGSERVICE+x}" = x ]; then ' +
          "printf '%s\\n' 'refused a Postgres URL: a URL password and PGSERVICE cannot be used together (the URL is not printed)' >&2; " +
          'exit 2; fi; exec "$@"'
      )} sh `
    : "";
  return (
    "\nDispatch local instance is up.\n" +
    `  Open (signed in as alice): ${baseUrl}/auth/_dev/signin?login=alice&next=/\n` +
    `  Sign in as bob:            ${baseUrl}/auth/_dev/signin?login=bob&next=/\n` +
    `  Seeded broadcast:          ${baseUrl}/agents/broadcasts/${handOver.broadcastId}\n` +
    `  Planner's live view:       ${baseUrl}/agents/${handOver.plannerSessionId}/live\n` +
    `  Agent bearer:              e2e-token (for a local Oh My Pi session: DISPATCH_URL=${baseUrl} ` +
    "DISPATCH_TOKEN=e2e-token, with DISPATCH_TOKEN_FILE unset since it wins)\n" +
    `  Database (truncated and reseeded on every start): ${database.url}\n` +
    (passwordLeftOut
      ? "  (The password of the DATABASE_URL you gave is printed nowhere here.)\n"
      : "") +
    `  Fake Envoy: live sessions GET ${fakeEnvoy}/v1/sessions; ` +
    `reseed them with PUT ${fakeEnvoy}/__fixture/sessions\n` +
    "  Run a spec against it from packages/dispatch (this empties the instance; restart it to " +
    "reseed)" +
    (passwordLeftOut
      ? ", with the password of the DATABASE_URL you gave exported as PGPASSWORD in that shell, " +
        "where the run's psql reads it"
      : "") +
    ":\n" +
    `    DISPATCH_E2E_REUSE_SERVERS=1 ${harnessEnvironment} ${receivingShellGuard}bunx ` +
    "playwright test --config e2e/playwright.config.ts --project=chromium e2e/broadcast.e2e.ts\n" +
    "Open exactly that origin: 'localhost' is another Host and the server refuses it (421).\n" +
    "Press Ctrl-C to stop."
  );
}
