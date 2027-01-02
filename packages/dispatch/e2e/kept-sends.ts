import type { Page } from "@playwright/test";

import { KEPT_SEND_RESUME_MS, type KeptWrite } from "../web/src/features/writes/write-storage";
import type { FakeSession } from "./agents";

type KeptStanding = "went out" | "re-pressed" | "stale" | "never out";

export function keptAgentSend(
  agent: FakeSession,
  key: string,
  body: string,
  standing: KeptStanding
): KeptWrite {
  const out = standing === "went out" || standing === "stale";
  return {
    carried: standing === "never out" ? null : "POST",
    detail: {
      draft: {
        ask: { multiple: false, options: [], urgency: "med" },
        draft: { body, replacement: "" },
      },
      mutationKey: ["agent-composer", agent.session_id],
      request: {
        ask: { multiple: false, options: [], urgency: "med" },
        draft: { body, replacement: "" },
        edit: null,
        kind: "comment",
        owner: { kind: "session", sessionId: agent.session_id },
        plainDelivery: "steer",
        replyTo: null,
        sendKey: key,
      },
    },
    key,
    keyed: true,
    kind: "composer",
    label: `Message to ${agent.title}`,
    login: "alice",
    made: "Sent",
    presentation: "composer",
    pressedAt: Date.now() - (standing === "stale" ? KEPT_SEND_RESUME_MS + 60_000 : 1_000),
    request:
      standing === "re-pressed"
        ? null
        : {
            body: { body, delivery: "steer" },
            method: "POST",
            path: `/api/v1/agents/${agent.session_id}/messages`,
          },
    sent: out,
    state: out ? { status: "sending" } : { status: "queued" },
    target: `session:${agent.session_id}`,
  };
}

export async function plantKept(page: Page, kept: KeptWrite): Promise<void> {
  await page.addInitScript(
    ({ name, value }) => {
      const planted = `e2e.planted:${name}`;
      if (window.sessionStorage.getItem(planted) !== null) return;
      window.sessionStorage.setItem(planted, "1");
      window.sessionStorage.setItem(name, value);
    },
    { name: `dispatch.write:${kept.key}`, value: JSON.stringify({ ...kept, version: 1 }) }
  );
}
