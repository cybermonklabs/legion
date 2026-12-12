/** The verified browser identities of the OIDC two-process profile (`DISPATCH_E2E_SIGNIN=oidc`,
 *  e2e/harness-signin.ts): each person signs in through the run's dev OIDC issuer as a verified
 *  issuer and subject of their own, queued at the issuer's loopback-only `POST /_dev/sign-in-as`,
 *  and Dispatch's own code flow (`/auth/start`, the issuer's authorization, `/auth/callback`)
 *  mints their cookies. Nothing here derives a subject from an email: each claim set is the dev
 *  issuer's verified claims of a person with a queued subject, the shape
 *  `testdata/identity/dev-oidc-id-token.reused-email-new-subject.runtime-verified.json` records
 *  (a runtime-generated, locally verified fixture, not a live provider answer), with this
 *  person's email and subject written in.
 *
 *  The issuer signs in the next person queued, and its queue is the issuer's own, so a sign-in
 *  here queues and authorizes as one step: every sign-in of this process waits for the one before
 *  it. A person a row reaches as `alice` or `bob` (the logins every other row names) is the
 *  verified person of that name below. */
import { readFileSync } from "node:fs";
import type { BrowserContext, Cookie } from "@playwright/test";

import { harnessPorts } from "./harness-ports";
import { type DispatchProcess, pinnedTo } from "./harness-processes";
import { oidcSignIn } from "./harness-signin";

/** A person as a verified identity provider names them: the email Dispatch knows them by, and
 *  the immutable subject the provider gives the account. */
export interface VerifiedPerson {
  readonly email: string;
  readonly subject: string;
}

/** The people of the verified rows. `aliceReassigned` is another account the provider gave
 *  Alice's address: the same email, another subject. `iapTwin` is a person whose email and
 *  subject are, character for character, those the signed-IAP pair's Alice carries (e2e
 *  github-account-link.multiprocess.e2e.ts, `iapPeople.alice`), signed in here under the dev OIDC
 *  issuer: the same email and subject from another issuer. */
export const verifiedPeople = {
  alice: { email: "alice@example.com", subject: "e2e-subject-alice-1" },
  aliceReassigned: { email: "alice@example.com", subject: "e2e-subject-alice-2" },
  bob: { email: "bob@example.com", subject: "e2e-subject-bob-1" },
  iapTwin: { email: "a.person@example.com", subject: "accounts.google.com:118000000000000000001" },
} as const satisfies Record<string, VerifiedPerson>;

/** The verified person a row's login names: `alice`, `bob`, or a verified person's email. */
export function verifiedPersonOf(login: string): VerifiedPerson {
  if (login === "alice") return verifiedPeople.alice;
  if (login === "bob") return verifiedPeople.bob;
  const found = Object.values(verifiedPeople).find(
    (person) => person.email === login.toLowerCase()
  );
  if (found === undefined) {
    throw new Error(
      `${login} names no verified person of e2e/verified-identity.ts; the OIDC profile signs in ` +
        "only people whose subject a fixture gives."
    );
  }
  return found;
}

/** The claims the dev issuer's fixture queued for a person with a subject of their own, read and
 *  checked once: a fixture of another shape stops the module rather than signing in a person
 *  with no claims. */
const queuedTemplate = queuedClaimsOf(
  JSON.parse(
    readFileSync(
      new URL(
        "./testdata/identity/dev-oidc-id-token.reused-email-new-subject.runtime-verified.json",
        import.meta.url
      ),
      "utf8"
    )
  )
);

function queuedClaimsOf(fixture: unknown): Readonly<Record<string, unknown>> {
  if (typeof fixture === "object" && fixture !== null && "queued_sign_in" in fixture) {
    const queued = fixture.queued_sign_in;
    if (typeof queued === "object" && queued !== null && "body" in queued) {
      const body = queued.body;
      if (typeof body === "object" && body !== null && "sub" in body) return { ...body };
    }
  }
  throw new Error("the identity fixture holds no queued_sign_in.body claims");
}

/** The ID token claims the dev issuer signs `person` in with: a federated sign-in pool user of
 *  the group the servers admit, named by their email, with their own subject. */
export function verifiedClaims(person: VerifiedPerson): Record<string, unknown> {
  const domain = person.email.split("@")[1] ?? "";
  return {
    ...queuedTemplate,
    "cognito:groups": [oidcSignIn.group],
    "cognito:username": `DevIdP_${person.email}`,
    email: person.email,
    hd: domain,
    sub: person.subject,
  };
}

/** The canonical Dispatch origin of this run: the round-robin proxy's, which both processes serve
 *  as DISPATCH_SERVER_URL and where the ONE registered GitHub callback lives. */
export function dispatchOrigin(): string {
  return `http://127.0.0.1:${harnessPorts().dispatch.port}`;
}

/** The second trusted Dispatch origin of this run: the same proxy under another host name, which
 *  e2e/run-server.sh names DISPATCH_SERVED_ORIGINS under the verified profile, as a deployment
 *  serves a second hostname. A browser keeps the two origins' cookies apart. */
export function secondDispatchOrigin(): string {
  return `http://localhost:${harnessPorts().dispatch.port}`;
}

/** Every cookie `response` sets, into `jar`, as Playwright takes one, host-only for `host`: a
 *  cookie set empty or with `Max-Age=0` is removed. */
function absorb(jar: Map<string, Cookie>, response: Response, host: string): void {
  for (const header of response.headers.getSetCookie()) {
    const [pair = "", ...attributes] = header.split(";");
    const assigned = pair.indexOf("=");
    const name = pair.slice(0, assigned).trim();
    const value = pair.slice(assigned + 1).trim();
    const cookie: Cookie = {
      domain: host,
      expires: -1,
      httpOnly: false,
      name,
      path: "/",
      sameSite: "Lax",
      secure: false,
      value,
    };
    let cleared = value === "";
    for (const attribute of attributes) {
      const equals = attribute.indexOf("=");
      const key = (equals === -1 ? attribute : attribute.slice(0, equals)).trim().toLowerCase();
      const setting = equals === -1 ? "" : attribute.slice(equals + 1).trim();
      if (key === "path") cookie.path = setting;
      else if (key === "httponly") cookie.httpOnly = true;
      else if (key === "secure") cookie.secure = true;
      else if (key === "samesite") {
        cookie.sameSite =
          setting.toLowerCase() === "strict"
            ? "Strict"
            : setting.toLowerCase() === "none"
              ? "None"
              : "Lax";
      } else if (key === "max-age") {
        if (Number(setting) <= 0) cleared = true;
        cookie.expires = Math.floor(Date.now() / 1000) + Number(setting);
      }
    }
    if (cleared) jar.delete(name);
    else jar.set(name, cookie);
  }
}

/** The `Cookie` header of `cookies`. */
export function cookieHeader(cookies: readonly Cookie[]): string {
  return cookies.map((cookie) => `${cookie.name}=${cookie.value}`).join("; ");
}

let signingIn: Promise<unknown> = Promise.resolve();

/** A fresh verified sign-in of `person` through Dispatch's own code flow at the canonical origin,
 *  answering every cookie it leaves the browser: the session cookie and whatever else the
 *  callback sets for it. With `target`, every request of the sign-in goes to that process. */
export function verifiedSignIn(
  person: VerifiedPerson,
  target?: DispatchProcess
): Promise<Cookie[]> {
  const run = signingIn.then(() => signInOnce(person, target));
  signingIn = run.catch(() => undefined);
  return run;
}

async function signInOnce(person: VerifiedPerson, target?: DispatchProcess): Promise<Cookie[]> {
  const origin = dispatchOrigin();
  const issuer = `http://127.0.0.1:${harnessPorts().signinIssuer.port}`;
  const queued = await fetch(`${issuer}/_dev/sign-in-as`, {
    body: JSON.stringify(verifiedClaims(person)),
    headers: { "Content-Type": "application/json" },
    method: "POST",
  });
  if (queued.status !== 204) {
    throw new Error(
      `queue ${person.subject} at the dev OIDC issuer: ${queued.status} ${await queued.text()}`
    );
  }
  const pin = target === undefined ? {} : pinnedTo(target);
  const jar = new Map<string, Cookie>();
  const start = await fetch(`${origin}/auth/start?next=%2F`, { headers: pin, redirect: "manual" });
  absorb(jar, start, "127.0.0.1");
  const authorizeUrl = start.headers.get("Location");
  if (start.status !== 302 || authorizeUrl === null) {
    throw new Error(`/auth/start for ${person.subject}: ${start.status} ${await start.text()}`);
  }
  const authorized = await fetch(authorizeUrl, { redirect: "manual" });
  const callbackUrl = authorized.headers.get("Location");
  if (authorized.status !== 302 || callbackUrl === null) {
    throw new Error(
      `the issuer's authorization of ${person.subject}: ${authorized.status} ${await authorized.text()}`
    );
  }
  const callback = await fetch(callbackUrl, {
    headers: { ...pin, Cookie: cookieHeader([...jar.values()]) },
    redirect: "manual",
  });
  absorb(jar, callback, "127.0.0.1");
  if (callback.status !== 302 || !jar.has("dsession")) {
    throw new Error(
      `/auth/callback for ${person.subject}: ${callback.status} ${await callback.text()}`
    );
  }
  return [...jar.values()];
}

const cached = new Map<string, Promise<Cookie[]>>();

/** The cookies of one verified sign-in of `person`, kept until the reset forgets them
 *  (`forgetVerifiedSessions`, which e2e/api.ts's `forgetSessions` calls): the API helpers of
 *  e2e/api.ts act as that person through them. A sign-in that fails is not kept. */
export function verifiedSessionCookies(
  person: VerifiedPerson,
  target?: DispatchProcess
): Promise<Cookie[]> {
  const key = `${target ?? ""} ${person.subject}`;
  const existing = cached.get(key);
  if (existing !== undefined) return existing;
  const made = verifiedSignIn(person, target);
  cached.set(key, made);
  made.catch(() => {
    if (cached.get(key) === made) cached.delete(key);
  });
  return made;
}

/** Forgets every kept verified sign-in: the reset removes the people and sessions they name. */
export function forgetVerifiedSessions(): void {
  cached.clear();
}

/** Signs `context` in as `person` with a fresh verified sign-in, on the canonical origin and, with
 *  `secondOrigin`, on the second trusted origin too: the cookies one sign-in at the shared signing
 *  key mints are valid on both, and a browser keeps them per host. Answers the cookies. */
export async function signInVerified(
  context: BrowserContext,
  person: VerifiedPerson,
  options: { readonly secondOrigin?: boolean } = {}
): Promise<Cookie[]> {
  const cookies = await verifiedSignIn(person);
  await context.addCookies(cookies);
  if (options.secondOrigin === true) {
    await context.addCookies(cookies.map((cookie) => ({ ...cookie, domain: "localhost" })));
  }
  return cookies;
}
