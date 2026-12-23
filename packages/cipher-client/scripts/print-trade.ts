import { readFile } from "node:fs/promises";
import { withoutTrailingSlashes } from "@legion/contracts/trailing-slash";
import { brokerTokenClient } from "../src/environment";

const ACCOUNT_TOKEN_FILE_VAR = "AGENT_SECRETS_ACCOUNT_TOKEN_FILE";
const INTROSPECT_PATH = "/v1/oauth/introspect";

function fail(code: number, message: string): never {
  process.stderr.write(`print-trade: ${message}\n`);
  process.exit(code);
}

const accountFile = (process.env[ACCOUNT_TOKEN_FILE_VAR] ?? "").trim();
if (accountFile === "") {
  fail(
    2,
    `${ACCOUNT_TOKEN_FILE_VAR} names no account token, so the trade's introspection could not be read: name the file of an account the broker lists in BROKER_API_ACCOUNTS`
  );
}
const made = await brokerTokenClient(process.env);
if (made?.client === undefined) {
  fail(
    2,
    "this environment makes no broker client: set AGENT_SECRETS_URL and AGENT_SECRETS_MACHINE_IDENTITY"
  );
}
const account = (await readFile(accountFile, "utf8")).trim();
let accessToken: string;
try {
  accessToken = (await made.client.token()).accessToken;
} catch (error) {
  fail(3, error instanceof Error ? error.message : String(error));
}
const brokerUrl = withoutTrailingSlashes((process.env.AGENT_SECRETS_URL ?? "").trim());
const answer = await fetch(`${brokerUrl}${INTROSPECT_PATH}`, {
  method: "POST",
  headers: {
    Authorization: `Bearer ${account}`,
    "Content-Type": "application/x-www-form-urlencoded",
  },
  body: new URLSearchParams({ token: accessToken }).toString(),
});
const body = await answer.text();
if (!answer.ok) {
  fail(4, `the broker answered the introspection ${answer.status}: ${body.trim()}`);
}
const read = JSON.parse(body) as Record<string, unknown>;
const text = (key: string): string => (typeof read[key] === "string" ? (read[key] as string) : "");
process.stdout.write(
  `${JSON.stringify({
    active: read.active === true,
    person: text("person"),
    service: text("service"),
    project_scope: text("project_scope"),
    projects: Array.isArray(read.projects) ? read.projects : [],
  })}\n`
);
