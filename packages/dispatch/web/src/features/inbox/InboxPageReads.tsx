import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Fragment, type ReactNode, useRef } from "react";

import { inboxQuery, whoAmIQuery } from "../../api/queries";
import type { Actor, InboxRow, MyReplyRow } from "../../api/types";
import { useCredentialAgentStates } from "../credentials/credential-scope";
import { useCredentialRequests } from "../credentials/pending";
import { ProofDocumentReads } from "../doc/ProofDocumentReads";
import { AgentNameReads } from "../refs/agent-name-reads";
import { useAgentRegistry } from "../refs/agent-registry";
import { MarkdownPreviewNames } from "../refs/MarkdownPreview";
import { PostPreviewNames } from "../refs/PostBody";
import { postDeletion } from "../refs/post-marks";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { PHONE_VIEWPORT_QUERY, READING_PANE_QUERY, useMediaQuery } from "../shell/useDialog";
import { AskCardReads } from "./AskCard";
import {
  drawnRows,
  type InboxBandView,
  inboxAsksOnly,
  inboxBands,
  inboxCandidates,
  inboxColumnPick,
  inboxShown,
} from "./inbox-list";
import { useInboxRoute } from "./inbox-route";
import { type InboxListRow, rowId } from "./list-row";
import { selectedPaneLanding } from "./pane-landing";
import { useFoldedGroups } from "./preferences";
import { ThreadBodyReads } from "./ThreadBodyReads";
import { useControlName } from "./useControlName";
import { useInboxThreadRows } from "./useInboxThreadRows";

/** A short question row's own accessible-name and preview readers, shared with the page. The
 *  row (`Inbox.tsx`'s `AskShortRow` in `ShortRowFrame`) draws its owner link, its question, its
 *  age, its marks, its controls and, on a phone, its asker; it draws no last replier, which only
 *  the card row's chip names (`InboxRowChip`), so the asker on a phone is the one actor it names. */
export function InboxAskRowReads({
  ask,
  phone,
}: {
  readonly ask: InboxRow;
  readonly phone: boolean;
}): ReactNode {
  const { reads } = useControlName(ask, undefined);
  const actors: (Actor | undefined)[] = [phone ? ask.author : undefined];
  return (
    <>
      {reads}
      <AgentNameReads actors={actors} />
      <MarkdownPreviewNames
        markdown={ask.question}
        source={textSourceOf("ask", ask.id, ask.issue_key)}
        tree={ask.question_tree}
        wholeText
      />
    </>
  );
}

/** Short thread rows name their owner and subject; only the phone row adds the reply's byline. */
export function InboxThreadRowReads({
  thread,
  phone,
}: {
  readonly thread: MyReplyRow;
  readonly phone: boolean;
}): ReactNode {
  const row = inboxThreadRow(thread);
  const actor: Actor | undefined =
    row.kind === "agent"
      ? { kind: "session", id: row.session.id }
      : phone
        ? row.reply.author
        : undefined;
  return (
    <>
      <AgentNameReads actors={[actor]} />
      <PostPreviewNames
        deleted={postDeletion(thread)}
        markdown={thread.subject}
        source={textSourceOf(textSourceKind(thread.kind), thread.thread_id, thread.issue?.key)}
        tree={thread.subject_tree}
        wholeText={!thread.subject_piece}
      />
    </>
  );
}

/** A cold Done keeps no row's place: the reader has changed no answer from it yet (`Inbox.tsx`'s
 *  `keptAt` starts empty). */
const NOTHING_KEPT: ReadonlyMap<string, string> = new Map();

/** The cold Inbox's bands and initial column pick use the mounted list's selectors. Done's
 *  answered asks come from the answers read, whose first page a Done landing carries
 *  (`seedInboxPage`); their rows read what they name as they mount, and this reads nothing for
 *  them. */
export function InboxPageReads(): ReactNode {
  const [route] = useInboxRoute();
  const inbox = useQuery(inboxQuery());
  const viewer = useQuery(whoAmIQuery()).data?.login;
  const list = useRef<HTMLElement | null>(null);
  const threads = useInboxThreadRows({
    asksOnly: inboxAsksOnly(route),
    keptAt: NOTHING_KEPT,
    listRef: list,
    show: route.show ?? "inbox",
  });
  const { folded } = useFoldedGroups(route.group ?? "priority");
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const column = useMediaQuery(READING_PANE_QUERY);
  const client = useQueryClient();
  const landed = useRef(selectedPaneLanding(client)).current;
  useAgentRegistry({ sessions: [route.agent] });
  useCredentialAgentStates(useCredentialRequests().requests);
  if (viewer === undefined || inbox.data === undefined || !threads.ready) return null;
  const now = Date.now();
  const shown = inboxShown(
    inboxCandidates(route, { asks: inbox.data, threads: threads.rows }, now),
    route,
    viewer
  );
  const bands = inboxBands(shown, route, viewer, now);
  const view: InboxBandView = {
    dismissed: route.show === "done",
    folded,
    pages: new Map(),
    snoozing: new Set(),
  };
  const listed = bands.flatMap((band) => band.rows.map((row) => ({ group: band.key, row })));
  const pick = inboxColumnPick(listed, view, route.item, undefined);
  const opened = new Set(folded);
  if (pick.opens !== undefined) opened.delete(pick.opens);
  const rows = bands.flatMap((band) => drawnRows(band.key, band.rows, { ...view, folded: opened }));
  const selected: InboxListRow | undefined = column
    ? listed.find(({ row }) => rowId(row) === pick.row)?.row
    : undefined;
  return (
    <>
      {rows.map((row) => (
        <Fragment key={rowId(row)}>
          {row.kind === "ask" ? (
            <InboxAskRowReads ask={row.ask} phone={phone} />
          ) : row.kind === "thread" ? (
            <InboxThreadRowReads thread={row.thread} phone={phone} />
          ) : null}
        </Fragment>
      ))}
      {selected?.kind === "ask" ? (
        <AskCardReads ask={selected.ask} />
      ) : selected?.kind === "thread" ? (
        <ThreadBodyReads thread={selected.thread} />
      ) : null}
      {selected !== undefined &&
      landed !== undefined &&
      rowId(selected).replace(/^(?:reply|agent):/, "") === landed.item ? (
        <ProofDocumentReads artifactId={landed.artifact} />
      ) : null}
    </>
  );
}
