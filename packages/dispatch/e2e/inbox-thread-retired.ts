import type { Page, Response } from "@playwright/test";
import {
  CONVERSATION_TEXT_BLOCKS,
  conversationTreeText,
  FROZEN_THREAD_BASE,
  type Json,
  type RetiredQuestionStage,
} from "./acceptance/inbox-thread-parity-compare";
import type { getArtifactText, getAsk, getInbox, getIssue } from "./api";
import { processPinHeader, responseAttributionHeader } from "./harness-processes";
import type { ParityThread } from "./inbox-thread-parity-seed";
import { readAskMenu } from "./inbox-thread-parity-snapshot";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect } from "./test";

interface ReadinessEvidence {
  schemaVersion: number;
  schemaCreatable: number;
  answer: { document: string; admission: Json; node: Json };
}

export function watchRetiredReadiness(page: Page, selected: { artifact: string; block: string }) {
  const ready = Promise.withResolvers<ReadinessEvidence>();
  const response = (read: Response) => {
    const url = new URL(read.url());
    if (
      url.pathname !== `/api/v2/artifacts/${selected.artifact}/blocks/${selected.block}/readiness`
    )
      return;
    void (async () => {
      expect(read.status()).toBe(200);
      ready.resolve({
        schemaVersion: Number(url.searchParams.get("schema_version")),
        schemaCreatable: Number(url.searchParams.get("schema_creatable")),
        answer: await read.json(),
      });
    })().catch(ready.reject);
  };
  page.on("response", response);
  return { read: () => ready.promise };
}

export async function captureRetiredQuestion(
  page: Page,
  thread: ParityThread,
  aliases: Record<string, string>,
  readiness: Awaited<ReturnType<ReturnType<typeof watchRetiredReadiness>["read"]>>,
  withMenu = false
): Promise<RetiredQuestionStage> {
  const paths: string[] = [];
  const frozen = async <T>(path: string): Promise<T> => {
    paths.push(path);
    const response = await page.context().request.get(path, {
      headers: {
        [processPinHeader]: "b",
        "Dispatch-Trees": "1",
        "Dispatch-Asks": "1",
      },
    });
    expect(response.status(), `frozen retired oracle ${path}`).toBe(200);
    const attribution = response.headers()[responseAttributionHeader.toLowerCase()];
    if (attribution === undefined) throw new Error("the retired oracle has no process attribution");
    expect(JSON.parse(attribution).process).toBe("b");
    return response.json();
  };
  const read = await frozen<Awaited<ReturnType<typeof getAsk>>>(`/api/v1/asks/${thread.id}`);
  if (read.replies === null || read.replies.length === 0)
    throw new Error("the frozen retired oracle has no nonempty conversation");
  const ask = read.ask;
  if (ask.block_artifact == null || ask.block_id === null || ask.issue_key === null)
    throw new Error("the retired oracle needs its real issue-owned decision");
  const artifact = ask.block_artifact.id;
  const block = ask.block_id;
  const text = await frozen<Awaited<ReturnType<typeof getArtifactText>>>(
    `/api/v1/artifacts/${artifact}/text?blocks=true`
  );
  const issue = await frozen<Awaited<ReturnType<typeof getIssue>>>(
    `/api/v1/issues/${ask.issue_key}`
  );
  const membership = await frozen<Awaited<ReturnType<typeof getInbox>>>("/api/v1/inbox");
  const metadataPath = `/api/v1/artifacts/${artifact}`;
  paths.push(metadataPath);
  const metadata = await page.context().request.get(metadataPath, {
    headers: { [processPinHeader]: "b" },
  });
  expect(metadata.status()).toBe(200);
  const attributed = metadata.headers()[responseAttributionHeader.toLowerCase()];
  if (attributed === undefined) throw new Error("the retirement read has no process attribution");
  expect(JSON.parse(attributed).process).toBe("b");
  const stored = JSON.parse(
    await sql(`select jsonb_build_object(
      'retiredAt', (select retired_at from artifact_retirements where artifact_id = ${sqlLiteral(artifact)}::uuid),
      'nodeKind', (select node_kind from asks where id = ${sqlLiteral(thread.id)}::uuid),
      'invalid', (select case when asserted then to_id else null end from graph_tuples
        where from_kind = 'ask' and from_id = ${sqlLiteral(thread.id)} and kind = 'invalid' and to_kind = 'value'
        order by seq desc limit 1),
      'readThrough', (select read_through from user_threads where login = 'alice' and thread_id = ${sqlLiteral(thread.id)}::uuid),
      'fleet', (select jsonb_agg(jsonb_build_object('version', schema_version, 'creatable', schema_creatable, 'commit', commit)) from server_processes))`)
  ) as {
    retiredAt: string | null;
    nodeKind: string | null;
    invalid: string | null;
    readThrough: string | null;
    fleet: { version: number; creatable: number; commit: string }[];
  };
  const escaped = block.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  const source = new RegExp(`^:::ask\\{#${escaped}[^\\n]*\\}\\n([\\s\\S]*?)^:::\\s*$`, "m").exec(
    text.markdown
  );
  const question = source?.[1].trim().split(/\n\s*\n/)[0] ?? "";
  const options = [...(source?.[1] ?? "").matchAll(/^- (.+)$/gm)].map((match) => match[1].trim());
  const served = text.asks?.find((entry) => entry.block_id === block);
  const labels = (ask.options ?? []).map((option) => option.label);
  const blockValid =
    stored.nodeKind === "ask" &&
    stored.invalid === null &&
    question !== "" &&
    question === ask.question &&
    options.length > 0 &&
    options.every((option) => option !== "") &&
    JSON.stringify(options) === JSON.stringify(labels);
  expect(ask.kind).toBe("question");
  expect(ask.state).toBe("open");
  expect(ask.answer).toBeNull();
  expect(ask.waiting_on_person).toBe("alice");
  expect(issue.closed_at).toBeNull();
  const replies = read.replies.map((reply) => ({
    id: aliases[reply.id] ?? reply.id,
    body: reply.deleted_at === null ? conversationTreeText(reply.body_tree) : "",
    deleted: reply.deleted_at !== null,
    edited: reply.deleted_at === null && reply.edited_at !== null,
  }));
  const menu = !withMenu
    ? null
    : (await readAskMenu(page)).map((entry) => {
        if (entry === null || typeof entry !== "object" || Array.isArray(entry))
          throw new Error("a retired menu item has no action");
        return { action: String(entry.action), disabled: entry.disabled === true };
      });
  const drawn = await page.evaluate(
    async ({ root, block, question, aliases, menu, textBlocks }) => {
      const pane = document.querySelector('[data-testid="inbox-pane"]');
      const context = pane?.querySelector("[data-inbox-retired-context]");
      const selected = context?.querySelector(
        `[data-block-id="${CSS.escape(block)}"][data-inbox-decision="${CSS.escape(root)}"]`
      );
      const words = (element: Element | null | undefined) =>
        (element?.textContent ?? "").replace(/\s+/g, " ").trim();
      const bodyWords = (node: Node): string => {
        if (node.nodeType === Node.TEXT_NODE) return node.textContent ?? "";
        const value = [...node.childNodes].map(bodyWords).join("");
        return textBlocks.includes(node.nodeName.toLowerCase()) ? `${value}\n` : value;
      };
      const matches = [...(selected?.querySelectorAll("p") ?? [])].filter(
        (node) => node.checkVisibility() && words(node) === question
      );
      const radios = [...(selected?.querySelectorAll('input[type="radio"]') ?? [])].filter((node) =>
        node.checkVisibility()
      );
      const buttons = [...(selected?.querySelectorAll("button") ?? [])].filter(
        (node) =>
          /^(Answer|Ask back|Save answer|Change answer)$/.test(words(node)) &&
          node.checkVisibility()
      );
      const identity = await (await fetch("/auth/whoami")).json();
      return {
        reader: String(identity.login),
        question:
          matches.length === 1 ? words(matches[0]) : `${matches.length} visible question copies`,
        options: radios.map((node) => words(node.closest("label"))),
        state:
          selected?.querySelector(`[data-ask-card="${CSS.escape(root)}"]`) == null
            ? "not-open"
            : "open",
        replies: [...(selected?.querySelectorAll("[data-inbox-ask-reply]") ?? [])].map((node) => {
          const deleted = node.querySelector("[data-post-deleted]") !== null;
          const id = node.getAttribute("data-inbox-ask-reply") ?? "";
          return {
            id: aliases[id] ?? id,
            body:
              deleted || node.firstElementChild === null
                ? ""
                : bodyWords(node.firstElementChild).replace(/\s+/g, " ").trim(),
            deleted,
            edited: !deleted && /(?:^|·\s*)edited(?:\W|$)/.test(words(node.lastElementChild)),
          };
        }),
        menu,
        primary:
          buttons.length === 1
            ? {
                name: words(buttons[0]),
                disabled: buttons[0].matches(":disabled, [aria-disabled=true]"),
              }
            : null,
        replyComposer: selected?.querySelector("[data-ask-thread] textarea") != null,
        retiredNotice: pane !== null && words(pane).includes("This document is retired."),
        retiredContextDrawn:
          context !== null && context !== undefined && selected !== null && selected !== undefined,
      };
    },
    {
      root: thread.id,
      block,
      question: ask.question,
      aliases,
      menu,
      textBlocks: CONVERSATION_TEXT_BLOCKS,
    }
  );
  return {
    source: {
      commit: FROZEN_THREAD_BASE,
      process: "b",
      paths,
      rules: [
        "packages/envoy/internal/dispatch/asks/invalid.go:PlanInvalidReasons",
        "packages/envoy/internal/dispatch/docs/schema_admission.go:schemaFleet.admits",
        "packages/envoy/internal/dispatch/docs/socket_admission.go:Service.authorize (admission.writable)",
        "packages/envoy/internal/dispatch/api/comment_create.go:describeAsk",
        "packages/envoy/internal/dispatch/api/comment_actions.go:lockedCommentForCorrection",
        "packages/dispatch/web/src/features/doc/typed-block-drawing.ts:askBlockFacts",
        "packages/dispatch/web/src/features/ask-body/useAskCardMenu.tsx:useAskCardMenu",
        "packages/dispatch/web/src/features/inbox/AskThread.tsx:takesReply",
        "dispatch://LINUX-3826/comment/b702a3ab-7d70-45a8-9964-aeb9c0dbf9f3",
      ],
    },
    facts: {
      retiredAt: stored.retiredAt,
      retiredHeader: metadata.headers()["dispatch-document-retired"] ?? null,
      blockValid,
      blockId: block,
      ownBlock: served !== undefined && !served.copied_from && !served.copied_from_document,
      member: membership.some((row) => row.id === thread.id),
      ownerOpen: issue.closed_at === null,
      waitingOnPerson: ask.waiting_on_person ?? "",
      answer: ask.answer as Json,
      readThrough: stored.readThrough,
      schema: {
        pageVersion: readiness.schemaVersion,
        pageCreatable: readiness.schemaCreatable,
        frozenVersion: stored.fleet[0]?.version ?? 0,
        fleet: stored.fleet,
      },
      read: { ask: read, text, readiness: readiness.answer } as unknown as Json,
    },
    expected: {
      reader: "alice",
      question: ask.question,
      options: [...labels, "Other"],
      state: ask.state,
      replies,
      menu: [
        { action: "hand-on", disabled: false },
        { action: "decline", disabled: false },
        { action: "define", disabled: true },
      ],
      primary: { name: "Ask back", disabled: true },
      replyComposer: false,
    },
    drawn,
  };
}
