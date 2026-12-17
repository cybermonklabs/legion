/** Making Google refuse one person, under `DISPATCH_E2E_SIGNIN=oidc` (e2e/harness-signin.ts),
 *  where the run's dev OIDC issuer stands in for Google. `refuseRefresh` has the issuer refuse
 *  every refresh token it issued that person so far, as Google refuses the refresh of a suspended
 *  or deleted account; a sign-in the person completes afterwards is served again. `ageConfirmation`
 *  dates the person's last confirmation back, whatever it held, so Dispatch asks the issuer about
 *  them at their next request rather than once the hour since their sign-in has passed. */
import { harnessPorts } from "./harness-ports";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";

/** Has the run's dev OIDC issuer refuse, invalid_grant, every refresh token it issued to `email`
 *  so far (its loopback-only `POST /_dev/refuse-refresh`). */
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

/** Makes `email`'s last confirmation `ageMs` milliseconds old, whatever it held before: a sign-out
 *  that forgets the confirmation (as main's does, setting `confirmed_at` to null) is dated back
 *  all the same. Dispatch reads the age by the database's clock, `now() - confirmed_at`, and asks
 *  the issuer about the person at their next request once it is an hour or more
 *  (identity.MembershipMaxAge). An address with no `people` row, a person who never signed in,
 *  is refused by name. */
export async function ageConfirmation(email: string, ageMs: number): Promise<void> {
  if (!Number.isSafeInteger(ageMs) || ageMs < 0) {
    throw new Error(`a confirmation's age is a whole number of milliseconds, not ${ageMs}`);
  }
  // A count, as a SELECT, so psql prints the one value and no UPDATE tag beside it.
  const aged = await sql(
    `WITH aged AS (UPDATE people SET confirmed_at = now() - ${ageMs} * interval '1 millisecond' ` +
      `WHERE email = ${sqlLiteral(email.trim().toLowerCase())} RETURNING 1) SELECT count(*) FROM aged`
  );
  if (aged !== "1") {
    throw new Error(`${email} has no people row to date back: they never signed in`);
  }
}
