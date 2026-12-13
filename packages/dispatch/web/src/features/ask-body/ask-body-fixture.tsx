import { expect } from "bun:test";
import type { QueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import type { Ask } from "../../api/types";
import type { AgentNames } from "../conversation/CachedAuthor";
import { answeredAsk } from "../inbox/ask-card-fixture";
import { useAskAnswerForm } from "../inbox/useAskAnswerForm";
import { AskBody } from "./AskBody";
import { type AskTextRenderer, markdownText } from "./ask-text";

/** A read the body has no business making: it fails, so a case that makes one fails. */
export const refuse = (): Promise<never> =>
  Promise.reject(new Error("the ask body sent a request"));

/** The asker: a person, whose name every surface draws as it is, from no read. */
export const ASKER = { id: "carol", kind: "user" } as const;

/** An open question asked by `ASKER`, which waits on the reader. */
export function openAsk(overrides: Partial<Ask> = {}): Ask {
  return answeredAsk({ answer: null, author: ASKER, state: "open", ...overrides });
}

/** The ask body drawn on its own, as a caller with no card around it draws it: with the form
 *  `useAskAnswerForm` answers, which reads no thread here (`readThread: false`). */
export function Body({
  agentNames = "live",
  ask,
  frame = "card",
  kindWords = false,
  renderText = markdownText,
  rewrite = refuse,
}: {
  agentNames?: AgentNames;
  ask: Ask;
  frame?: "block" | "card";
  kindWords?: boolean;
  renderText?: AskTextRenderer;
  rewrite?: Parameters<typeof AskBody>[0]["rewrite"];
}): ReactNode {
  const form = useAskAnswerForm({
    ask,
    getAskThread: refuse,
    readThread: false,
  });
  return (
    <AskBody
      agentNames={agentNames}
      ask={ask}
      documentLink
      form={form}
      frame={frame}
      kindWords={kindWords}
      renderText={renderText}
      rewrite={rewrite}
    />
  );
}

/** The ask body's root, the one element its mark names. */
export function bodyOf(container: HTMLElement): HTMLElement {
  const bodies = container.querySelectorAll<HTMLElement>("[data-ask-body]");
  expect(bodies).toHaveLength(1);
  const body = bodies[0];
  if (body === undefined) throw new Error("no ask body was drawn");
  return body;
}

/** `client` with what its cache holds kept fresh, so the body reads nothing. */
export function heldReads(client: QueryClient): QueryClient {
  client.setDefaultOptions({
    mutations: { retry: false },
    queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
  });
  return client;
}
