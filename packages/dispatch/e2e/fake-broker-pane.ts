import { createHash } from "node:crypto";

import { brokerError, legionDaemonSessionPrefix, strictBody } from "./fake-broker-exchange";
import { jwkThumbprint } from "./fake-broker-token";

export const subjectTokenTypePaneSession = "urn:envoy:params:oauth:token-type:pane-session";

const subjectTokenTypeHeader = "X-Subject-Token-Type";

const personPodSessionPrefix = "pod/";

const paneSessionRetentionMs = 24 * 60 * 60 * 1000;

const thumbprintShape = /^[A-Za-z0-9_-]{43}$/;

const paneTradeRefused =
  "No live pane session registration admits this trade's session for this machine and the key this trade proved: a pane trades only under the session its box's daemon registered for its key.";

interface PaneSessionRow {
  readonly thumbprint: string;
  readonly generation: number;
  readonly expiresAt: number;
  released: boolean;
}

export interface PaneState {
  readonly rows: Map<string, PaneSessionRow>;
  readonly holders: Map<string, string>;
}

export function emptyPaneState(): PaneState {
  return { rows: new Map(), holders: new Map() };
}

function rowKey(machine: string, session: string): string {
  return `${machine}\u0000${session}`;
}

function paneSessionName(session: string): boolean {
  return (
    new TextEncoder().encode(session).length <= 200 &&
    /^[\p{L}\p{M}\p{N}\p{P}\p{S}]+$/u.test(session) &&
    !/[*>]/.test(session) &&
    !session.startsWith(personPodSessionPrefix) &&
    !session.startsWith(legionDaemonSessionPrefix)
  );
}

function registrarOf(request: Request): string | Response {
  const header = request.headers.get("Authorization") ?? "";
  const token = header.startsWith("Bearer ") ? header.slice("Bearer ".length) : "";
  if (token === "" || (request.headers.get(subjectTokenTypeHeader) ?? "") === "") {
    return brokerError(
      401,
      "MACHINE_TOKEN_INVALID",
      `the machine subject token does not verify as the token exchange verifies the subject token of the type ${subjectTokenTypeHeader} names`
    );
  }
  return `account:fake-machine-${createHash("sha256").update(token).digest("hex").slice(0, 16)}`;
}

export async function registerPaneSession(pane: PaneState, request: Request): Promise<Response> {
  const machine = registrarOf(request);
  if (machine instanceof Response) return machine;
  const body = await strictBody(request, ["session", "thumbprint", "generation"]);
  if (
    body === undefined ||
    !(body.session == null || typeof body.session === "string") ||
    !(body.thumbprint == null || typeof body.thumbprint === "string") ||
    !(body.generation == null || Number.isSafeInteger(body.generation))
  ) {
    return brokerError(
      400,
      "INVALID_REQUEST",
      "the body is not POST /v1/oauth/exchange/pane-sessions's shape"
    );
  }
  const session = (body.session as string | null | undefined) ?? "";
  const thumbprint = (body.thumbprint as string | null | undefined) ?? "";
  const generation = (body.generation as number | null | undefined) ?? 0;
  if (!thumbprintShape.test(thumbprint)) {
    return brokerError(
      400,
      "THUMBPRINT_INVALID",
      "the thumbprint is required and must be a key's RFC 7638 SHA-256 thumbprint: 43 base64url characters, unpadded"
    );
  }
  if (generation < 0) {
    return brokerError(
      400,
      "GENERATION_INVALID",
      `the generation must be 0 or more, not ${generation}`
    );
  }
  if (!paneSessionName(session)) {
    return brokerError(
      400,
      "SESSION_INVALID",
      `the registration of ${machine} names the session ${JSON.stringify(session)}, which no pane trades under: a session name is printable, carries no whitespace, '*' or '>', is at most 200 bytes, and opens neither ${personPodSessionPrefix} nor ${legionDaemonSessionPrefix}`
    );
  }
  const holder = pane.holders.get(session);
  if (holder !== undefined && holder !== machine) {
    console.log(
      `fake broker: refused ${machine}'s registration of the pane session ${session}: ${holder} holds the name`
    );
    return brokerError(
      409,
      "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR",
      `the session name ${session} is bound to another registrar, ${holder}, which registered it first and holds it for good`
    );
  }
  pane.holders.set(session, machine);
  const key = rowKey(machine, session);
  const now = Date.now();
  const existing = pane.rows.get(key);
  const live = existing !== undefined && existing.expiresAt > now && !existing.released;
  let row: PaneSessionRow;
  if (live && generation < existing.generation) {
    row = existing;
    console.log(
      `fake broker: did not write ${machine}'s registration of the pane session ${session}: it holds generation ${existing.generation}, above ${generation}`
    );
  } else {
    row = {
      thumbprint,
      generation,
      expiresAt: Math.max(existing?.expiresAt ?? 0, now + paneSessionRetentionMs),
      released: false,
    };
    pane.rows.set(key, row);
    console.log(
      `fake broker: registered a pane of ${machine} for session ${session}, thumbprint ${thumbprint}, generation ${generation}${live && existing.thumbprint !== thumbprint ? `, replacing thumbprint ${existing.thumbprint}` : ""}`
    );
  }
  return Response.json({
    machine,
    session,
    thumbprint: row.thumbprint,
    generation: row.generation,
    expires_at: new Date(row.expiresAt).toISOString(),
  });
}

export async function releasePaneSession(pane: PaneState, request: Request): Promise<Response> {
  const machine = registrarOf(request);
  if (machine instanceof Response) return machine;
  const body = await strictBody(request, ["session", "generation"]);
  if (
    body === undefined ||
    !(body.session == null || typeof body.session === "string") ||
    !(body.generation == null || Number.isSafeInteger(body.generation))
  ) {
    return brokerError(
      400,
      "INVALID_REQUEST",
      "the body is not POST /v1/oauth/exchange/pane-sessions/release's shape"
    );
  }
  const session = (body.session as string | null | undefined) ?? "";
  const generation = (body.generation as number | null | undefined) ?? 0;
  if (generation < 0) {
    return brokerError(
      400,
      "GENERATION_INVALID",
      `the generation must be 0 or more, not ${generation}`
    );
  }
  const row = pane.rows.get(rowKey(machine, session));
  let released = 0;
  if (row !== undefined && row.generation <= generation && row.expiresAt > Date.now()) {
    row.released = true;
    released = 1;
  }
  console.log(
    `fake broker: released ${machine}'s registration of the pane session ${session} at generation ${generation}: ${released}`
  );
  return Response.json({ session, released });
}

export async function paneTradeRefusal(
  pane: PaneState,
  form: URLSearchParams,
  key: JsonWebKey
): Promise<Response | undefined> {
  if (form.get("subject_token_type") !== subjectTokenTypePaneSession) return undefined;
  if ((form.get("actor_token") ?? "") !== "" || (form.get("actor_token_type") ?? "") !== "") {
    return Response.json(
      {
        error: "invalid_request",
        error_description:
          "A pane's trade carries no actor token: a pane acts for nobody but its own session.",
      },
      { status: 400 }
    );
  }
  if ((form.get("scope") ?? "").split(" ").includes("read")) {
    return Response.json(
      {
        error: "invalid_request",
        error_description: "A pane's trade is minted whole and cannot trade for 'read'.",
      },
      { status: 400 }
    );
  }
  const machine = form.get("subject_token") ?? "";
  const session = form.get("session") ?? "";
  const row =
    machine !== "" && paneSessionName(session)
      ? pane.rows.get(rowKey(machine, session))
      : undefined;
  const jkt = await jwkThumbprint(key);
  if (row === undefined || row.released || row.expiresAt <= Date.now()) {
    console.log(`fake broker: refused a pane's trade under ${session}: no live registration`);
  } else if (row.thumbprint !== jkt) {
    console.log(
      `fake broker: refused a pane's trade under ${session}: proved with ${jkt}, bound to ${row.thumbprint}`
    );
  } else {
    return undefined;
  }
  return Response.json(
    { error: "invalid_grant", error_description: paneTradeRefused },
    { status: 400 }
  );
}
