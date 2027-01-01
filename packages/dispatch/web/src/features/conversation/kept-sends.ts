import { DELIVERY_CAPABILITIES } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_LIVE_VIEW_MESSAGE_SOURCE } from "@legion/contracts/dispatch-api-limits";
import { ASK_URGENCIES } from "@legion/contracts/dispatch-tools-constants";

import type { Actor } from "../../api/types";
import { partyMention } from "../refs/party-mention";
import { type Shape, shape } from "../writes/tab-storage";
import type { CarriedBlock } from "./block-spans";
import type { ComposerAnchor, ReplyTarget } from "./composer-model";
import { type SentDraft, type SentEdit, type SentRequest, saveCommentEdit } from "./send-request";

type KeptEdit = string | { readonly base?: string; readonly id: string };

interface KeptEditSave {
  readonly blocks?: CarriedBlock[];
  readonly ifMatch: string;
}

export type KeptReplyTo = Omit<ReplyTarget, "parentKind"> & {
  readonly parentKind: ReplyTarget["parentKind"] | "message";
};

type KeptSentRequest = Omit<SentRequest, "draft" | "edit" | "replyTo" | "trimsBody"> & {
  readonly asWritten?: true;
  readonly commentRoutes?: true;
  readonly draft: KeptDraft;
  readonly edit: KeptEdit | null;
  readonly editSave?: KeptEditSave;
  readonly replyTo: KeptReplyTo | null;
};

export interface KeptComposerSend {
  readonly draft: { readonly ask: SentRequest["ask"]; readonly draft: KeptDraft };
  readonly mutationKey: readonly string[];
  readonly request: KeptSentRequest;
  readonly rowKey?: string;
  readonly stoppedSend?: KeptSentRequest;
}

export const keptAsk = shape.record({
  multiple: shape.boolean,
  options: shape.array(
    shape.record({ description: shape.optional(shape.string), label: shape.string })
  ),
  urgency: shape.oneOf(...ASK_URGENCIES),
});

interface KeptMention {
  readonly end: number;
  readonly start: number;
  readonly target: string;
  readonly text: string;
}

export interface KeptDraft extends SentDraft {
  readonly mentions?: readonly KeptMention[];
}

export const keptDraft = shape.record({
  body: shape.string,
  mentions: shape.optional(
    shape.array(
      shape.record({
        end: shape.number,
        start: shape.number,
        target: shape.string,
        text: shape.string,
      })
    )
  ),
  replacement: shape.string,
}) satisfies Shape<KeptDraft>;

const keptDelivery = shape.oneOf(...DELIVERY_CAPABILITIES);

const keptActor = shape.either(
  shape.record({ id: shape.string, kind: shape.oneOf("user") }),
  shape.record({
    id: shape.string,
    kind: shape.oneOf("session"),
    origin: shape.optional(
      shape.record({
        cwd: shape.optional(shape.string),
        host: shape.optional(shape.string),
        machine: shape.optional(shape.string),
        pane: shape.optional(shape.string),
        session_title: shape.optional(shape.string),
        tmux: shape.optional(shape.string),
      })
    ),
    owner: shape.optional(shape.string),
    service: shape.optional(shape.string),
  }),
  shape.record({ id: shape.string, kind: shape.oneOf("system") })
) satisfies Shape<Actor>;

const keptEdit = shape.either(
  shape.string,
  shape.record({ base: shape.optional(shape.string), id: shape.string })
) satisfies Shape<KeptEdit>;

const keptEditSave = shape.record({
  blocks: shape.optional(shape.array(shape.record({ from: shape.number, id: shape.string }))),
  ifMatch: shape.string,
}) satisfies Shape<KeptEditSave>;

export const keptAnchor = shape.either(
  shape.record({
    apart: shape.oneOf(true),
    artifact: shape.string,
    mark_id: shape.string,
    quote: shape.string,
  }),
  shape.record({
    artifact: shape.string,
    mark_id: shape.string,
    placement: shape.optional(
      shape.record({
        blockId: shape.nullable(shape.string),
        prefix: shape.string,
        readings: shape.number,
        suffix: shape.string,
      })
    ),
    quote: shape.string,
  }),
  shape.record({ artifact: shape.string, occurrence: shape.number, quote: shape.string }),
  shape.record({
    artifact: shape.string,
    block_range: shape.record({
      block_id: shape.string,
      from: shape.number,
      quote: shape.string,
      to: shape.number,
    }),
    quote: shape.string,
  }),
  shape.record({ artifact: shape.string, quote: shape.string, source_snapshot: shape.string })
) satisfies Shape<ComposerAnchor>;

export const keptKind = shape.oneOf("ask", "comment", "suggestion");

export const keptOwner = shape.either(
  shape.record({ issueKey: shape.string, kind: shape.oneOf("issue") }),
  shape.record({
    artifactId: shape.string,
    kind: shape.oneOf("artifact"),
    project: shape.string,
  }),
  shape.record({ kind: shape.oneOf("session"), sessionId: shape.string })
);

export const keptReplyTo = shape.record({
  actor: keptActor,
  excerpt: shape.string,
  id: shape.string,
  mentions: shape.optional(
    shape.array(shape.record({ target: shape.string, title: shape.string }))
  ),
  parentKind: shape.oneOf("ask", "comment", "message"),
  questionDocument: shape.optional(shape.nullable(shape.string)),
  root: shape.optional(shape.string),
  thread: shape.optional(shape.record({ delivery: keptDelivery, target: shape.string })),
  to: shape.optional(shape.string),
}) satisfies Shape<KeptReplyTo>;

export const keptSeeds = shape.array(shape.record({ target: shape.string, text: shape.string }));

export const keptStatement = shape.record({
  artifact: shape.string,
  quote: shape.string,
  row: shape.string,
});

const keptRequest = shape.record({
  anchor: shape.optional(keptAnchor),
  asWritten: shape.optional(shape.oneOf(true)),
  ask: keptAsk,
  commentRoutes: shape.optional(shape.oneOf(true)),
  draft: keptDraft,
  edit: shape.nullable(keptEdit),
  editSave: shape.optional(keptEditSave),
  kind: keptKind,
  mentions: shape.optional(shape.array(shape.string)),
  messageSource: shape.optional(shape.oneOf(DISPATCH_LIVE_VIEW_MESSAGE_SOURCE)),
  owner: keptOwner,
  pickedDelivery: shape.optional(keptDelivery),
  plainDelivery: keptDelivery,
  replyTo: shape.nullable(keptReplyTo),
  seeds: shape.optional(keptSeeds),
  sendKey: shape.string,
  statement: shape.optional(keptStatement),
}) satisfies Shape<KeptSentRequest>;

export const keptComposerSend = shape.record({
  draft: shape.record({ ask: keptAsk, draft: keptDraft }),
  mutationKey: shape.array(shape.string),
  request: keptRequest,
  rowKey: shape.optional(shape.string),
  stoppedSend: shape.optional(keptRequest),
}) satisfies Shape<KeptComposerSend>;

function restoredEdit(edit: KeptEdit, kept: KeptEditSave | undefined): SentEdit {
  const { base, id } = typeof edit === "string" ? { base: undefined, id: edit } : edit;
  return kept === undefined
    ? { base, id, olderBuild: true, save: saveCommentEdit }
    : { base, blocks: kept.blocks, id, ifMatch: kept.ifMatch, save: saveCommentEdit };
}

export function keptRequestOf({ edit, trimsBody, ...sent }: SentRequest): KeptSentRequest {
  const request = trimsBody === true ? sent : { ...sent, asWritten: true as const };
  if (edit === undefined) return { ...request, commentRoutes: true, edit: null };
  const { base, blocks, id, ifMatch } = edit;
  const kept = { ...request, edit: { base, id } };
  if (ifMatch === undefined) return kept;
  return {
    ...kept,
    editSave: blocks === undefined ? { ifMatch } : { blocks: [...blocks], ifMatch },
  };
}

export function restoredReplyTo(replyTo: KeptReplyTo | null): ReplyTarget | null {
  if (replyTo === null) return null;
  const { parentKind } = replyTo;
  return { ...replyTo, parentKind: parentKind === "message" ? "comment" : parentKind };
}

export function restoredRequest({
  asWritten,
  commentRoutes: _,
  draft,
  edit,
  editSave,
  replyTo,
  ...request
}: KeptSentRequest): SentRequest {
  return {
    ...request,
    ...(asWritten === true ? {} : { trimsBody: true as const }),
    draft: restoredDraft(draft),
    edit: edit === null ? undefined : restoredEdit(edit, editSave),
    replyTo: restoredReplyTo(replyTo),
  };
}

export function restoredDraft({ body, mentions, replacement }: KeptDraft): SentDraft {
  if (mentions === undefined) {
    return { body, replacement };
  }
  const written = [...mentions]
    .sort((one, other) => other.start - one.start)
    .reduce((text, mention) => {
      const { end, start } = mention;
      const words = `@${mention.text}`;
      if (!Number.isInteger(start) || !Number.isInteger(end) || start < 0 || end > text.length) {
        return text;
      }
      if (text.slice(start, end) !== words) {
        return text;
      }
      const link = partyMention(mention.target, mention.text) ?? words;
      return `${text.slice(0, start)}${link}${text.slice(end)}`;
    }, body);
  return { body: written, replacement };
}
