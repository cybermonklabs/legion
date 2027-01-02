import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
import { keyMintedAt } from "../../lib/send-key";
import { keptLinesSignedOut } from "../conversation-tree/kept-lines";
import {
  answerDraftsSignedIn,
  answerDraftsSignedOut,
  reloadAnswerDrafts,
} from "../inbox/answer-drafts";
import {
  reloadReplyDrafts,
  replyDraftsSignedIn,
  replyDraftsSignedOut,
} from "../inbox/reply-drafts";
import { createDraftStore } from "../writes/draft-store";
import { type Shape, shape } from "../writes/tab-storage";
import {
  type ComposerAnchor,
  type ComposerKind,
  type ComposerOwner,
  type ReplyTarget,
  sameAnchor,
} from "./composer-model";
import "./held-sends";
import type { HeldSend } from "./held-sends";
import {
  type KeptDraft,
  keptAnchor,
  keptAsk,
  keptDraft,
  keptKind,
  keptOwner,
  keptReplyTo,
  keptSeeds,
  keptStatement,
  restoredDraft,
} from "./kept-sends";
import {
  type SentDraft,
  type SentRequest,
  type StatementAnchor,
  sameStatement,
} from "./send-request";

export interface AwayDraft {
  readonly anchor?: ComposerAnchor;
  readonly ask?: SentRequest["ask"];
  readonly base?: string;
  readonly draft: SentDraft;
  readonly kind?: ComposerKind;
  readonly owner: ComposerOwner;
  readonly replyTo: ReplyTarget | null;
  readonly seeds?: SentRequest["seeds"];
  readonly statement?: StatementAnchor;
}

export type AwayAddress = Pick<AwayDraft, "replyTo" | "statement"> & {
  readonly anchor: ComposerAnchor | undefined;
};

export function awayAddressOf(away: AwayDraft): AwayAddress {
  return { anchor: away.anchor, replyTo: away.replyTo, statement: away.statement };
}

export function awayDraftOf(held: HeldSend): AwayDraft {
  const { anchor, kind, owner, replyTo, statement } = held.request;
  return { anchor, ask: held.draft.ask, draft: held.draft.draft, kind, owner, replyTo, statement };
}

export function sameReply(a: ReplyTarget | null, b: ReplyTarget | null): boolean {
  return (a?.id ?? null) === (b?.id ?? null);
}

export function sameTarget(
  a: Pick<AwayDraft, "replyTo" | "statement">,
  b: Pick<AwayDraft, "replyTo" | "statement">
): boolean {
  return sameReply(a.replyTo, b.replyTo) && sameStatement(a.statement, b.statement);
}

function sameAway(away: AwayDraft, at: AwayAddress): boolean {
  return sameTarget(away, at) && sameAnchor(away.anchor, at.anchor);
}

export interface SearchSendDraft {
  readonly draftPressedAt?: number;
  readonly key: string;
  readonly text: string;
}

export function searchDraftTime(
  { draftPressedAt, key }: Pick<SearchSendDraft, "draftPressedAt" | "key">,
  fallback = 0
): number {
  return draftPressedAt ?? keyMintedAt(key) ?? fallback;
}

export interface UnsentDrafts {
  read(name: string): SentDraft | undefined;
  useKept(name: string): boolean;
  useUnsent(name: string): SentDraft | undefined;
  signedIn(login: string | undefined): void;
  signedOut(login: string): void;
  write(name: string, draft: SentDraft | undefined): void;
  readAway(
    name: string,
    replyTo: ReplyTarget | null,
    anchor?: ComposerAnchor,
    statement?: StatementAnchor
  ): AwayDraft | undefined;
  useAway(name: string): readonly AwayDraft[];
  keepAway(name: string, away: AwayDraft): void;
  forgetAway(name: string, at: AwayAddress): void;
  useSearchSend(issue: string | undefined): SearchSendDraft | undefined;
  keepSearchSend(issue: string, draft: SearchSendDraft): boolean;
  forgetSearchSend(issue: string, key: string): void;
}

type KeptAway = Omit<AwayDraft, "draft"> & { readonly draft: KeptDraft };

const keptAway = shape.record({
  anchor: shape.optional(keptAnchor),
  ask: shape.optional(keptAsk),
  base: shape.optional(shape.string),
  draft: keptDraft,
  kind: shape.optional(keptKind),
  owner: keptOwner,
  replyTo: shape.nullable(keptReplyTo),
  seeds: shape.optional(keptSeeds),
  statement: shape.optional(keptStatement),
}) satisfies Shape<KeptAway>;

function parsed(kept: string): unknown {
  if (kept === "") return undefined;
  try {
    return JSON.parse(kept);
  } catch {
    return undefined;
  }
}

function parseAway(kept: string): readonly AwayDraft[] {
  const list = parsed(kept);
  return Array.isArray(list)
    ? list.filter(keptAway).map((away) => ({ ...away, draft: restoredDraft(away.draft) }))
    : [];
}

function parseSent(kept: string): SentDraft | undefined {
  const draft = parsed(kept);
  return keptDraft(draft) ? restoredDraft(draft) : undefined;
}

const searchSendDrafts = shape.array(
  shape.record({
    draftPressedAt: shape.optional(shape.number),
    key: shape.string,
    text: shape.string,
  })
);

function parseSearchSends(kept: string): readonly SearchSendDraft[] {
  const drafts = parsed(kept);
  return searchSendDrafts(drafts) ? drafts : [];
}

const drafts = new WeakMap<QueryClient, UnsentDrafts>();

export function unsentDraftsOf(client: QueryClient): UnsentDrafts {
  let unsent = drafts.get(client);
  if (unsent === undefined) {
    const store = createDraftStore("unsent");
    const awayStore = createDraftStore("away");
    function useUnsent(name: string): SentDraft | undefined {
      const [kept] = store.useDraft(name);
      return useMemo(() => parseSent(kept), [kept]);
    }
    function useKept(name: string): boolean {
      return store.useSelected(name, (kept) => keptDraft(parsed(kept)));
    }
    function useAway(name: string): readonly AwayDraft[] {
      const [kept] = awayStore.useDraft(name);
      return useMemo(() => parseAway(kept), [kept]);
    }
    const writeAway = (name: string, at: AwayAddress, away: AwayDraft | undefined) =>
      awayStore.set(name, (kept) => {
        const others = parseAway(kept).filter((other) => !sameAway(other, at));
        const next = away === undefined ? others : [...others, away];
        return next.length === 0 ? "" : JSON.stringify(next);
      });
    const writeSearchSend = (issue: string, key: string, draft: SearchSendDraft | undefined) =>
      store.setIfKept(`search-agent-send:${issue}`, (kept) => {
        const others = parseSearchSends(kept).filter((other) => other.key !== key);
        const next = draft === undefined ? others : [...others, draft];
        return next.length === 0 ? "" : JSON.stringify(next);
      });
    unsent = {
      forgetAway: (name, at) => writeAway(name, at, undefined),
      forgetSearchSend: (issue, key) => writeSearchSend(issue, key, undefined),
      keepAway: (name, away) => writeAway(name, awayAddressOf(away), away),
      keepSearchSend: (issue, draft) => writeSearchSend(issue, draft.key, draft),
      read: (name) => parseSent(store.read(name)),
      readAway: (name, replyTo, anchor, statement) =>
        parseAway(awayStore.read(name)).find((away) =>
          sameAway(away, { anchor, replyTo, statement })
        ),
      signedIn: (login) => {
        store.signedIn(login);
        awayStore.signedIn(login);
      },
      signedOut: (login) => {
        store.signedOut(login);
        awayStore.signedOut(login);
      },
      useAway,
      useKept,
      useSearchSend(issue) {
        const [kept] = store.useDraft(`search-agent-send:${issue ?? ""}`);
        return useMemo(
          () =>
            [...parseSearchSends(kept)]
              .sort((a, b) => searchDraftTime(a) - searchDraftTime(b))
              .at(-1),
          [kept]
        );
      },
      useUnsent,
      write: (name, draft) => store.set(name, draft === undefined ? "" : JSON.stringify(draft)),
    };
    drafts.set(client, unsent);
  }
  return unsent;
}

export function useUnsentDrafts(): UnsentDrafts {
  return unsentDraftsOf(useQueryClient());
}

export function draftStoresSignedIn(client: QueryClient, login: string | undefined): void {
  unsentDraftsOf(client).signedIn(login);
  answerDraftsSignedIn(login);
  replyDraftsSignedIn(login);
}

export function draftStoresSignedOut(client: QueryClient, login: string): void {
  unsentDraftsOf(client).signedOut(login);
  answerDraftsSignedOut(login);
  replyDraftsSignedOut(login);
  keptLinesSignedOut(login);
}

export function draftStoresReloaded(): void {
  reloadAnswerDrafts();
  reloadReplyDrafts();
}
