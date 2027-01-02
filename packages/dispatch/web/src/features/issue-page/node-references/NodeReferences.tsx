import type { GraphReferences, ReferenceTarget } from "@legion/contracts";
import { shortDay, Time } from "@legion/design/forms";
import { skipToken, useQuery } from "@tanstack/react-query";
import { type ReactNode, useId, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../../../api/client";
import { useStateNow } from "../../../api/page-error";
import { referenceTargetsQuery } from "../../../api/queries";
import { ListMoreControl } from "../../../components/ShowMore";
import { useRetryHandOff } from "../../../hooks/useFocusHandOff";
import { pageInkText, pageQuietText, pressClearanceAbove } from "../../../theme/shell-classes";
import { useReadAgainFocus } from "../../doc/read-again-focus";
import { markdownClassName } from "../../refs/markdown-engine";
import { referencesQuery } from "../../refs/reference-queries";
import { standsFailed } from "../../refs/reference-target";
import { drawsEdge } from "../../refs/referenced-by-kinds";
import { parseNodeReference, referenceHref } from "../../refs/routes";
import { useReferenceTargets } from "../../refs/useReferenceTargets";
import { DetailsErrorLine, retryRead } from "../details-error";
import { useListPages } from "../details-leaves";
import type { FocusedNode } from "../focused-node";
import { useMarginDrawer } from "../margin-slot";
import { useIssueNames } from "../one-line";
import { PageButton } from "../PageButton";
import { authorText, pageChrome } from "../page-structure";
import { ANSWER_LINES, CONTROL_LABELS, NODE_REFERENCES_WORDS } from "../page-words";
import { ROW_LINK } from "../row-references";
import {
  citingBlockRefs,
  issueItemWords,
  type ReferenceRow,
  referenceRows,
} from "./references-list";

const EDGE_WORDS: Readonly<Record<string, string>> = NODE_REFERENCES_WORDS.edges;
const KIND_WORDS: Readonly<Record<string, string>> = NODE_REFERENCES_WORDS.kinds;

const NO_ITEM_WORDS: ReadonlyMap<string, string> = new Map();

const NO_ROWS: readonly ReferenceRow[] = [];

const NO_EDGES: Readonly<NonNullable<GraphReferences["edges"]>> = [];
const NO_TARGETS: readonly ReferenceTarget[] = [];

function useIssueItemWords(
  issueKey: string | undefined,
  open: boolean
): ReadonlyMap<string, string> {
  const asks = useQuery({
    enabled: false,
    queryFn: issueKey === undefined ? skipToken : () => api.listIssueAsks(issueKey, "all"),
    queryKey: ["asks", issueKey],
  });
  const comments = useQuery({
    enabled: false,
    queryFn: issueKey === undefined ? skipToken : () => api.listComments(issueKey),
    queryKey: ["comments", issueKey],
  });
  const messages = useQuery({
    enabled: false,
    queryFn: issueKey === undefined ? skipToken : () => api.listIssueMessages(issueKey),
    queryKey: ["issue-messages", issueKey],
  });
  return useMemo(
    () =>
      open
        ? issueItemWords({ asks: asks.data, comments: comments.data, messages: messages.data })
        : NO_ITEM_WORDS,
    [asks.data, comments.data, messages.data, open]
  );
}

export function NodeReferences({
  node,
  reference,
}: {
  node: Pick<FocusedNode, "id" | "type">;
  reference: string | undefined;
}): ReactNode {
  const drawer = useMarginDrawer();
  const panelId = useId();
  const [openedOn, setOpenedOn] = useState<string | undefined>(undefined);
  if (openedOn !== undefined && openedOn !== node.id) setOpenedOn(undefined);
  const addressed = node.type === "issue" ? undefined : reference;
  const open = addressed !== undefined && openedOn === node.id;
  const reading = open && (drawer === undefined || drawer.open);
  const query = useQuery({ ...referencesQuery(addressed), enabled: reading });
  const stateNow = useStateNow(referencesQuery(addressed).queryKey);
  const here = addressed === undefined ? undefined : parseNodeReference(addressed);
  const issueKey = here !== undefined && "key" in here ? here.key : undefined;
  const itemWords = useIssueItemWords(issueKey, open);
  const known = useIssueNames(issueKey);
  const edges = useMemo(
    () => (open ? (query.data?.edges ?? NO_EDGES).filter(drawsEdge) : NO_EDGES),
    [open, query.data]
  );
  const lineRefs = useMemo(() => citingBlockRefs(edges, itemWords), [edges, itemWords]);
  const targets = useReferenceTargets({
    ...referenceTargetsQuery(lineRefs),
    enabled: reading && lineRefs.length > 0,
  }).data?.targets;
  const rows = useMemo(
    () =>
      open ? referenceRows(itemWords, edges, targets ?? NO_TARGETS, known, issueKey) : NO_ROWS,
    [edges, issueKey, itemWords, known, open, targets]
  );
  const toggle = useRef<HTMLButtonElement>(null);
  const retry = useRetryHandOff(() => toggle.current);
  const failed = standsFailed(query);
  if (addressed === undefined) {
    return null;
  }
  return (
    <section
      aria-label={NODE_REFERENCES_WORDS.what_references}
      className={`mt-2 ${pressClearanceAbove}`}
      data-node-references={node.id}
    >
      <PageButton
        aria-controls={panelId}
        aria-expanded={open}
        onClick={() => setOpenedOn(open ? undefined : node.id)}
        ref={toggle}
      >
        {NODE_REFERENCES_WORDS.what_references}
      </PageButton>
      {open ? (
        <ReferenceList id={panelId} issueKey={issueKey} readingAgain={query.isPending} rows={rows}>
          {reading && query.isPending && !failed ? (
            <p className={`mt-1 text-xs ${pageQuietText}`} {...pageChrome}>
              {ANSWER_LINES.references_loading}
            </p>
          ) : null}
          {failed ? (
            <div className="mt-1">
              <DetailsErrorLine
                error={query.error}
                failure={query.errorUpdateCount}
                message={ANSWER_LINES.references_unreadable}
                onRetry={retryRead(query)}
                {...retry}
                retrying={query.fetchStatus !== "idle"}
                stateNow={stateNow}
              />
            </div>
          ) : null}
          {query.data !== undefined && rows.length === 0 ? (
            <p className={`mt-1 text-xs ${pageQuietText}`} {...pageChrome}>
              {CONTROL_LABELS.none}
            </p>
          ) : null}
        </ReferenceList>
      ) : null}
    </section>
  );
}

function ReferenceList({
  children,
  id,
  issueKey,
  readingAgain,
  rows,
}: {
  children: ReactNode;
  id: string;
  issueKey: string | undefined;
  readingAgain: boolean;
  rows: readonly ReferenceRow[];
}): ReactNode {
  const pages = useListPages<HTMLUListElement>();
  const panel = useRef<HTMLDivElement>(null);
  const focus = useReadAgainFocus({
    attribute: "data-reference-row",
    holder: panel,
    readingAgain,
  });
  return (
    <div
      {...focus}
      className={`outline-none ${pressClearanceAbove}`}
      id={id}
      ref={panel}
      tabIndex={-1}
    >
      {children}
      {rows.length === 0 ? null : (
        <ul className="mt-1 flex min-w-0 flex-col gap-1" ref={pages.list}>
          {rows.slice(0, pages.drawn).map((row) => {
            const route = row.ref === undefined ? undefined : parseNodeReference(row.ref);
            const href = route === undefined ? undefined : referenceHref(route);
            const word = EDGE_WORDS[row.kind] ?? KIND_WORDS[row.nodeKind];
            const named = row.words !== "";
            const elsewhere = row.source !== undefined && row.source !== issueKey;
            const text = named ? row.words : (word ?? "");
            const drawn = row.code ? (
              <span className={markdownClassName}>
                <code>{text}</code>
              </span>
            ) : (
              text
            );
            return (
              <li
                className="flex min-w-0 items-baseline gap-2 text-sm"
                data-reference-row={row.key}
                key={row.key}
              >
                {word === undefined || !named ? null : (
                  <span className={`shrink-0 text-xs ${pageQuietText}`} {...pageChrome}>
                    {word}
                  </span>
                )}
                {text === "" ? null : href === undefined ? (
                  <span
                    className="min-w-0 [overflow-wrap:anywhere]"
                    {...(named ? authorText : pageChrome)}
                  >
                    {drawn}
                  </span>
                ) : (
                  <Link
                    className={`dispatch-inline-link min-w-0 flex-1 [overflow-wrap:anywhere] ${ROW_LINK} ${pageInkText}`}
                    to={href}
                    {...(named ? authorText : pageChrome)}
                  >
                    {drawn}
                  </Link>
                )}
                <span
                  className={`shrink-0 text-xs whitespace-nowrap ${pageQuietText}`}
                  data-reference-facts=""
                >
                  {elsewhere ? (
                    <>
                      <span data-reference-source="" {...authorText}>
                        {row.source}
                      </span>
                      <span {...pageChrome}> · </span>
                    </>
                  ) : null}
                  <Time
                    {...authorText}
                    data-reference-time=""
                    value={{ dateTime: row.at, relative: shortDay(row.at) }}
                  />
                </span>
              </li>
            );
          })}
        </ul>
      )}
      <ListMoreControl className="mt-1" more={pages.more(rows.length)} />
    </div>
  );
}
