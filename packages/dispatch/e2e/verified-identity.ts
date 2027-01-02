import { readFileSync } from "node:fs";
import type { BrowserContext, Cookie } from "@playwright/test";

import { keepTodaysConversation } from "./conversation-option";
import { harnessPorts } from "./harness-ports";
import { type DispatchProcess, pinnedTo } from "./harness-processes";
import { oidcSignIn } from "./harness-signin";
import { keepTodaysIssuePage } from "./issue-page-option";

export interface VerifiedPerson {
  readonly email: string;
  readonly subject: string;
}

export const verifiedPeople = {
  alice: { email: "alice@example.com", subject: "e2e-subject-alice-1" },
  aliceReassigned: { email: "alice@example.com", subject: "e2e-subject-alice-2" },
  bob: { email: "bob@example.com", subject: "e2e-subject-bob-1" },
  iapTwin: { email: "a.person@example.com", subject: "accounts.google.com:118000000000000000001" },
} as const satisfies Record<string, VerifiedPerson>;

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

export function dispatchOrigin(): string {
  return `http://127.0.0.1:${harnessPorts().dispatch.port}`;
}

export function secondDispatchOrigin(): string {
  return `http://localhost:${harnessPorts().dispatch.port}`;
}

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

export function cookieHeader(cookies: readonly Cookie[]): string {
  return cookies.map((cookie) => `${cookie.name}=${cookie.value}`).join("; ");
}

let signingIn: Promise<unknown> = Promise.resolve();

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

export function forgetVerifiedSessions(): void {
  cached.clear();
}

export async function signInVerified(
  context: BrowserContext,
  person: VerifiedPerson,
  options: { readonly secondOrigin?: boolean } = {}
): Promise<Cookie[]> {
  const cookies = await verifiedSignIn(person);
  await context.addCookies(cookies);
  await keepTodaysConversation(context, person.email);
  await keepTodaysIssuePage(context, person.email);
  if (options.secondOrigin === true) {
    await context.addCookies(cookies.map((cookie) => ({ ...cookie, domain: "localhost" })));
  }
  return cookies;
}
