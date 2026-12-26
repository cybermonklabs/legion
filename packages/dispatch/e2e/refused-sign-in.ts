import { harnessPorts } from "./harness-ports";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";

export async function refuseRefresh(email: string): Promise<void> {
  const issuer = `http://127.0.0.1:${harnessPorts().signinIssuer.port}`;
  const answer = await fetch(`${issuer}/_dev/refuse-refresh`, {
    body: JSON.stringify({ email }),
    headers: { "Content-Type": "application/json" },
    method: "POST",
  });
  if (answer.status !== 204) {
    throw new Error(
      `refuse ${email}'s refresh at the dev OIDC issuer: ${answer.status} ${await answer.text()}`
    );
  }
}

export async function ageConfirmation(email: string, ageMs: number): Promise<void> {
  if (!Number.isSafeInteger(ageMs) || ageMs < 0) {
    throw new Error(`a confirmation's age is a whole number of milliseconds, not ${ageMs}`);
  }
  const address = sqlLiteral(email.trim().toLowerCase());
  const rows = await sql(
    `WITH person AS (SELECT 1 FROM people WHERE email = ${address}), ` +
      `aged AS (UPDATE people SET confirmed_at = now() - ${ageMs} * interval '1 millisecond' ` +
      `WHERE email = ${address} AND refresh_token IS NOT NULL RETURNING 1) ` +
      "SELECT count(*) FROM person"
  );
  if (rows !== "1") {
    throw new Error(`${email} has no people row to date back: they never signed in`);
  }
}
