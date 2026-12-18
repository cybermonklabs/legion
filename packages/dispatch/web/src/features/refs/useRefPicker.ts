import { snippetSegments } from "@legion/contracts/dispatch-snippet";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { withoutComments } from "@legion/proof-editor/raw-html";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useLayoutEffect, useMemo, useState } from "react";

import { apiErrorMessage, isSourceNotFound } from "../../api/client";
import { issueCollaboratorsQuery, usersQuery, whoAmIQuery } from "../../api/queries";
import { drawsFailure, drawsLoading } from "../../api/read-failure";
import { readerOf, requestQueryRead } from "../../api/read-purpose";
import { useKeptReadError } from "../../api/read-retry";
import type { ArtifactWithTrees, GraphReferences, SearchResult } from "../../api/types";
import { readRecents } from "../search/recents";
import { searchResultKind, stepActive } from "../search/search-model";
import { useTieredSearch } from "../search/useTieredSearch";
import { useCachedAgentText } from "./AgentName";
import { agentsQuery, useAgentRows } from "./agent-registry";
import { withBlock } from "./block-reference";
import { headRefs } from "./head-refs";
import { partyOfAddress } from "./party-mention";
import { type MentionOption, mentionOptions, stoppedRoleOptions } from "./party-options";
import {
  insertionFor,
  matchesPickerDoor,
  matchesQuery,
  REF_PICKER_DEFAULT_WORDS,
  REF_PICKER_QUERY_MIN,
  REF_PICKER_SEARCH_LIMIT,
  REF_PICKER_SEARCHED_KINDS,
  REF_PICKER_TEXT_MAX,
  type RefPickerAgent,
  type RefPickerDoor,
  type RefPickerInsertion,
  type RefPickerKeyResult,
  type RefPickerKind,
  type RefPickerLinks,
  type RefPickerParties,
  type RefPickerRow,
  type RefPickerState,
  type RefPickerTrigger,
  type RefPickerWords,
  rankPickerRows,
  readTrigger,
} from "./ref-picker";
import { agentArtifactsQuery, architectureQuery } from "./reference-target";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  documentRoute,
  nodeRouteFromHref,
  parseNodeReference,
  shortForm,
} from "./routes";
import { cutScope, EMPTY_CUT } from "./task-comments";
import { textSourceKind, textSourceOf } from "./text-references";
import { bodyWordsOf } from "./tree-fragment";

/** The draft's reference pills share the picker's keystroke debounce. */
export { KEYSTROKE_DEBOUNCE_MS as SEARCH_DEBOUNCE_MS } from "../search/useTieredSearch";

/** What a host tells the picker: the draft it holds, where the caret is in it, and which issue
 *  and project the box belongs to. A ProseMirror or assistant-ui host passes the text of the
 *  block the caret is in and the caret's offset within it, and maps the insertion's offsets
 *  back; a `<textarea>` host passes its value and `selectionStart`. */
export interface RefPickerOptions {
  readonly text: string;
  readonly caret: number;
  /** A new comment that delivers can pick only parties the server can route. */
  readonly delivers?: boolean;
  /** The issue supplies its collaborators, before people outside the issue. */
  readonly issueKey?: string;
  /** The project whose components the picker offers; taken from the issue's key when the box
   *  names an issue and no project of its own. */
  readonly project?: string;
  /** False while the host wants no picker - a field that is disabled, or a send in flight. */
  readonly enabled?: boolean;
  /** How the host's text holds a link (`RefPickerLinks`): Markdown, unless the host is a
   *  ProseMirror document, whose links are marks, so its text holds no address a door could
   *  stand in and a party's pick is its mention wherever the caret is. */
  readonly links?: RefPickerLinks;
  /** Words to use for row kinds, notices and controls. Hosts otherwise use the defaults. */
  readonly words?: RefPickerWords;
}

/** What a host needs to draw the picker and to serve its keyboard. */
export interface RefPicker {
  /** Whether a door is open at the caret. */
  readonly open: boolean;
  readonly door: RefPickerDoor | undefined;
  /** The rows in display and keyboard order. */
  readonly rows: readonly RefPickerRow[];
  /** The highlighted row's id, which a host puts in `aria-activedescendant`. */
  readonly activeId: string | undefined;
  /** What the list is while it holds no rows; `RefPickerWords.states` has each one's words. */
  readonly state: RefPickerState;
  /** Why a meaning search was refused, while the keyword rows stay available. */
  readonly searchFailure?: string;
  /** Search is pending and no current row can be picked. Held rows may still be visible. */
  readonly selectionPending: boolean;
  /** Whether the lookup of live agents and roles finished. */
  readonly parties: RefPickerParties;
  /** The one instruction row, while the query is too short for the search route to answer. */
  readonly instruction: string | undefined;
  /** What the list says under the opened row once its parts are read and hold none, in the
   *  words of their kind (`RefPickerWords.parts`); undefined otherwise. */
  readonly partsNote: string | undefined;
  /** What the picker did with a key the host handed it, and the insertion when it took a row. */
  readonly pressKey: (key: string) => RefPickerKeyResult;
  /** Takes the row the reader clicked. */
  readonly take: (id: string) => RefPickerInsertion | undefined;
  /** Highlights the row the pointer is on. */
  readonly highlight: (id: string) => void;
  /** Lists what the row opens, which costs one read: a node's `part_of` backlinks, or an
   *  agent's conversation's artifacts. */
  readonly openParts: (id: string) => void;
}

/** One line of somebody's text, cut to what a row holds where no reference crosses the cut
 *  (`headRefs`), so a row drawn as written never ends in half of one. */
function oneLine(text: string): string {
  return headRefs(text.replace(/\s+/gu, " ").trim(), REF_PICKER_TEXT_MAX, "…");
}

/** The words a hit matched, which are all an ask, a comment, a message or a block is named by -
 *  and all a hit is named by when its owner answered no title or name at all. The server marks
 *  the matched words in a snippet; a row draws the text under those marks, as its plain words
 *  where the server sent the snippet's tree (`RefPickerRow.prose`): the snippet is the record's
 *  own text, cut, so the row names the record it is, as the search palette does.
 *
 *  `label` is what the row draws until the reader's engine answers, and where the server sent no
 *  tree. A comment or a message is a body, whose HTML comments, Legion's footer among them, draw
 *  as nothing while any other raw HTML reads as written. The server reads a body's snippet in the
 *  body mode, which tells a comment from a `<!--` in code, so such a hit's label is the words of
 *  that tree (`bodyWordsOf`); a hit with no tree, which only a client that asked for none gets,
 *  is its snippet with every `<!--` read as a comment, in code or not (`withoutComments`).
 *
 *  The snippet's tree is a cut of the record's text, which may have dropped the task around a
 *  `<!-- -->` or the words after it, so the row draws it with a cut's scope: the comments the
 *  server judged on the whole text to be the task form's (`snippet_tree_task_comments`), and
 *  none where it names none (`EMPTY_CUT`). */
function matchedWords(hit: SearchResult): Pick<RefPickerRow, "label" | "prose"> {
  const markdown = snippetSegments(hit.snippet)
    .map((segment) => segment.text)
    .join("");
  const tree = hit.snippet_tree;
  const body = hit.kind === "comment" || hit.kind === "message";
  const label = oneLine(
    !body ? markdown : tree === undefined ? withoutComments(markdown) : bodyWordsOf(tree)
  );
  const issue = hit.owner.kind === "issue" ? hit.owner.key : undefined;
  const source = textSourceOf(textSourceKind(hit.kind), hit.id, issue);
  if (tree === undefined) return { label };
  const taskComments = cutScope(hit.snippet_tree_task_comments ?? []);
  return { label, prose: { markdown, source, taskComments, tree } };
}

/** What a hit's node row is called: the thing's own name where it has one - an issue's title, a
 *  document's file name - else the words that matched (`matchedWords`). */
function hitLabel(hit: SearchResult): Pick<RefPickerRow, "label" | "prose"> {
  const named =
    hit.kind === "issue" && hit.owner.kind === "issue"
      ? hit.owner.title
      : hit.kind === "document"
        ? (hit.artifact?.name ?? (hit.owner.kind === "document" ? hit.owner.name : hit.owner.title))
        : undefined;
  return named === undefined ? matchedWords(hit) : { label: named };
}

/** The rows the search answered. A hit whose `href` names no address is left out, which is how
 *  a message with no issue - no address, and none for its blocks either - is never offered. An
 *  issue holds no blocks of its own; its spec document does.
 *
 *  Each hit is its node's row, under one id whichever half of the search answered it, so the
 *  whole search's answer keeps the keyword half's highlight on it. The whole search also names
 *  the block its meaning matched (`block_id`), which a document's `href` carries as its `#b-`
 *  fragment: that block is a row of its own after its node's, of its block kind, named by the
 *  words that matched and written as the block's address. Any other fragment is the node's own
 *  name for itself - an ask typed in a document is named by its typed block - and is kept. */
function searchRows(hits: readonly SearchResult[]): RefPickerRow[] {
  return hits.flatMap((hit) => {
    const route = nodeRouteFromHref(hit.href);
    const kind = searchResultKind(hit.kind);
    if (route === undefined || kind === undefined) return [];
    const matched = hit.block_id ?? undefined;
    const holder =
      kind === "document" &&
      matched !== undefined &&
      "block" in route &&
      route.block?.id === matched
        ? { ...route, block: undefined }
        : route;
    const ownBlock = "block" in holder && holder.block !== undefined;
    const reference = buildDispatchReference(holder);
    // An ask in a document links to its anchor there. Its parts belong to the ask,
    // not to the document that holds that anchor.
    let partsHolder = ownBlock ? undefined : holder;
    if (kind === "ask" && ownBlock) {
      if (hit.owner.kind === "issue" && hit.owner.key !== undefined) {
        partsHolder = { id: hit.id, key: hit.owner.key, kind: "ask" };
      } else if (holder.kind === "document") {
        partsHolder = { ...holder, block: undefined, item: { id: hit.id, kind: "ask" } };
      }
    }
    const node: RefPickerRow = {
      detail: shortForm(holder),
      id: `ref-picker-${kind}-${reference}`,
      kind,
      ...hitLabel(hit),
      reference,
      ...(kind === "issue" || partsHolder === undefined
        ? {}
        : { parts: { address: buildDispatchReference(partsHolder), kind: "blocks" } as const }),
    };
    const block = matched === undefined ? undefined : withBlock(partsHolder, matched);
    if (block === undefined) return [node];
    const blockReference = buildDispatchReference(block);
    const blockKind = blockKindOf(kind);
    return [
      node,
      {
        detail: blockDetail(node, block),
        id: `ref-picker-${blockKind}-${blockReference}`,
        kind: blockKind,
        ...matchedWords(hit),
        reference: blockReference,
      },
    ];
  });
}

/** A party's row: a session, or a role a session holds, by the one list the composer's delivery
 *  modes read (`party-options.ts`), so a party offered here and the same party offered as a
 *  mention cannot be two rules about who is running. Each row carries the session it names - the
 *  session itself, or the one holding the role - which the list draws with its running state. A
 *  session's row opens its conversation's documents, as a node's opens its blocks; a role holds
 *  none of its own. */
function partyRow(
  option: MentionOption,
  delivers: boolean,
  named: string
): RefPickerRow | undefined {
  // A `role:<token>` option names a role; a `session:` one names a session, which is the pair
  // `partyOfAddress` reads an address by (`party-mention.ts`).
  const party = partyOfAddress(option.target);
  if (delivers && party === undefined) return undefined;
  // A session option's holder is its own name, which is its row's label.
  // The row names its agent by `named`, as its host's words ask (`RefPickerWords.sessionNames`):
  // the image the list draws the agent as (`RowAgent`), and the head of a role's detail, which
  // the list cuts that name off.
  const agent: RefPickerAgent = {
    sessionId: option.sessionId,
    storedTitle: option.sessionTitle,
    words: named,
  };
  if (party?.kind === "role") {
    return {
      agent,
      detail: `${named} · ${option.detail}`,
      id: `ref-picker-role-${party.role}`,
      kind: "role",
      label: party.role,
      reference: buildDispatchReference({ kind: "role", role: party.role }),
      ...(option.lastSeen === undefined ? {} : { seen: option.lastSeen }),
    };
  }
  const reference = buildDispatchReference({ kind: "agent-session", session: option.sessionId });
  return {
    agent,
    detail: option.detail,
    id: `ref-picker-agent-${option.sessionId}`,
    kind: "agent",
    label: option.title,
    parts: { kind: "documents", session: option.sessionId },
    reference,
    ...(option.lastSeen === undefined ? {} : { seen: option.lastSeen }),
  };
}

/** The documents of an agent's conversation, newest first as the route lists them: each a
 *  `document` row like an issue's or a project's, named by its file name and written as its own
 *  `dispatch://agent/<session>/artifact/<slug>` address. A file holds no blocks, so its row opens
 *  nothing. */
function documentRows(artifacts: readonly ArtifactWithTrees[]): RefPickerRow[] {
  return artifacts.map((artifact) => {
    const route = documentRoute(artifact);
    return {
      detail: shortForm(route),
      id: `ref-picker-agent-document-${artifact.id}`,
      kind: "document",
      label: artifact.name,
      reference: buildDispatchReference(route),
    };
  });
}

/** The kind a block of a node of `kind` is listed under: an ask's blocks are its parts. */
function blockKindOf(kind: RefPickerKind): RefPickerKind {
  if (kind === "ask") return "ask-part";
  if (kind === "comment") return "comment-block";
  if (kind === "message") return "message-block";
  return "document-block";
}

/** A block row's detail: where the block is, after the name of the node that holds it where that
 *  node has one. A document is named by its file name. An ask, a comment or a message has no
 *  name: its row is worded by the words a search matched, which change with the query and which
 *  a matched block's own row draws as well, so the block's address names its holder alone. */
function blockDetail(
  holder: Pick<RefPickerRow, "kind" | "label">,
  block: DispatchReferenceRoute
): string {
  return holder.kind === "document" ? `${holder.label} · ${shortForm(block)}` : shortForm(block);
}

/** The blocks of one node, from its `part_of` backlinks: an edge of that kind runs from the
 *  block to the node that holds it, so a node's parts are its backlinks of that kind, and each
 *  edge's excerpt carries the block's own first words, with the tree the server read them into
 *  (`RefPickerRow.prose`). A block's record is the one its node names as its parent - its
 *  document, or the ask, comment or message it is a part of - whose document names a `#id` in
 *  it. An excerpt is a cut of the block's text, whose tree the server reads with the task form's
 *  comment already left out where it can tell, so the row draws it with the empty cut. */
function blockRows(
  holder: Pick<RefPickerRow, "kind" | "label">,
  address: string,
  references: GraphReferences
): RefPickerRow[] {
  const route = parseNodeReference(address);
  if (route === undefined) return [];
  // A node nothing points at is answered with `edges` null, which is the empty list: no blocks.
  return (references.edges ?? []).flatMap((edge) => {
    const blockId = edge.node.block_id;
    if (edge.kind !== "part_of" || edge.node.kind !== "block" || blockId === undefined) return [];
    const blockRoute = withBlock(route, blockId);
    if (blockRoute === undefined) return [];
    const markdown = edge.excerpt?.text ?? "";
    const tree = edge.excerpt?.text_tree;
    const parent = edge.node.parent;
    const source = textSourceOf(
      textSourceKind(parent?.kind ?? ""),
      parent?.id,
      edge.node.issue_key
    );
    return [
      {
        detail: blockDetail(holder, blockRoute),
        id: `ref-picker-block-${blockId}`,
        kind: blockKindOf(holder.kind),
        label: oneLine(markdown),
        reference: buildDispatchReference(blockRoute),
        ...(tree === undefined
          ? {}
          : { prose: { markdown, source, taskComments: EMPTY_CUT, tree } }),
      },
    ];
  });
}

/** What the agent and role rows' own source is, which no other read can speak for: a list the
 *  picker is still waiting on, refilling, or unreachable leaves no agent or role row, and rows
 *  missing with nothing said about them read as "no agent". A list that answered is `listed`,
 *  and so is one that neither answered nor is on its way, which no read of it reports. */
function partiesState(live: {
  /** Whether the read answered: the rows are the list it answered with. */
  readonly current: boolean;
  readonly isError: boolean;
  readonly isPending: boolean;
  readonly refilling: boolean;
}): RefPickerParties {
  if (live.current) return "listed";
  if (live.refilling) return "refilling";
  if (live.isPending) return "loading";
  if (live.isError) return "unreachable";
  return "listed";
}

/**
 * The reference picker's rows and its keyboard, over every kind Dispatch holds. Each source is
 * read only while a door is open, and only the search is read per keystroke - debounced, with
 * the door's kinds and a small limit, and never below two characters but for a single digit
 * after `#`, which names an issue by its number: the route refuses any other shorter query.
 * The parties come from the registry the shell already polls, and the people from the issue's
 * collaborators and everyone who has signed in; a project's components are read once and
 * filtered here; a node's blocks are read only when the reader opens that node's row, and an
 * agent's documents only when the reader opens its row.
 */
export function useRefPicker({
  caret,
  delivers = false,
  enabled = true,
  issueKey,
  links = "markdown",
  project,
  text,
  words = REF_PICKER_DEFAULT_WORDS,
}: RefPickerOptions): RefPicker {
  const trigger = enabled ? readTrigger(text, caret, links) : undefined;
  // The trigger the reader dismissed with Escape stays shut while they type on after it: Escape
  // leaves the character they typed, and the picker must not open again on the next letter.
  const [dismissed, setDismissed] = useState<RefPickerTrigger | undefined>(undefined);
  const dismissedHere =
    dismissed !== undefined &&
    trigger?.start === dismissed.start &&
    trigger.chars === dismissed.chars;
  if (dismissed !== undefined && !dismissedHere) setDismissed(undefined);
  const open = trigger !== undefined && !dismissedHere;
  const query = open ? trigger.query : "";
  const [activeId, setActiveId] = useState<string | undefined>(undefined);
  const [selectionQuery, setSelectionQuery] = useState(query);
  const sameQuery = selectionQuery === query;
  if (!sameQuery) {
    setSelectionQuery(query);
    setActiveId(undefined);
  }
  /** The row whose parts the reader opened - its id, so a row the query lists again is the
   *  same row - while they are open. */
  const [openedId, setOpenedId] = useState<string | undefined>(undefined);
  // A closed picker holds no highlight: the next open starts on its own first row, rather than
  // on a row this open never drew - the same row, listed again, would otherwise be what Enter
  // takes.
  if (!open && activeId !== undefined) setActiveId(undefined);
  if (!open && openedId !== undefined) setOpenedId(undefined);
  // Each trigger the reader opens is its own stretch of typing, counted again whenever the open
  // trigger changes - closed, opened again, or another one at another place or door - so the
  // search never holds an answer of an earlier trigger as this one's (`holdWithin`).
  const standing = open ? `${trigger.chars}@${trigger.start}` : undefined;
  const [stretch, setStretch] = useState({ count: 0, standing });
  if (stretch.standing !== standing) setStretch({ count: stretch.count + 1, standing });

  const door = trigger?.door;
  const componentProject =
    project ?? (issueKey === undefined ? undefined : issueKey.slice(0, issueKey.lastIndexOf("-")));
  const wordsToFind = query.trim();
  const minimumLength =
    door === "issues" && /^[0-9]$/u.test(wordsToFind) ? 1 : REF_PICKER_QUERY_MIN;
  const searching =
    open &&
    door !== "parties" &&
    wordsToFind.length >= minimumLength &&
    wordsToFind.length <= SEARCH_QUERY_MAX;
  const {
    search,
    waiting: typing,
    wholeError,
  } = useTieredSearch({
    enabled: searching,
    holdWithin: String(stretch.count),
    minimumLength,
    request: {
      kind: door === "issues" ? ["issue"] : [...REF_PICKER_SEARCHED_KINDS],
      limit: REF_PICKER_SEARCH_LIMIT,
      number_project: componentProject,
    },
    words: wordsToFind,
  });
  const readsParties = open && (door === "parties" || (door === "all" && query !== ""));
  const live = useAgentRows(readsParties);
  const { refetch: refreshAgents } = live;
  useEffect(() => {
    // Refresh as the picker starts to read parties even if the cached list is fresh, but
    // share a read already in flight. The shell's registry poller keeps the list fresh while
    // the picker reads parties.
    if (readsParties) void refreshAgents({ cancelRefetch: false });
  }, [readsParties, refreshAgents]);
  const agentText = useCachedAgentText();
  const readsCollaborators = readsParties && issueKey !== undefined;
  const collaborators = useQuery({
    ...issueCollaboratorsQuery(issueKey),
    enabled: readsCollaborators,
  });
  const readsUsers = readsParties;
  const users = useQuery({ ...usersQuery(), enabled: readsUsers });
  const showsRecents = open && door !== "parties" && query === "";
  const viewer = useQuery({ ...whoAmIQuery(), enabled: false });
  const readsComponents = open && door === "all" && query !== "" && componentProject !== undefined;
  const architecture = useQuery({
    ...architectureQuery(componentProject),
    enabled: readsComponents,
  });
  // The failure the components' read last saw, kept while it is read again: a 404 is an answer.
  const architectureError = useKeptReadError(
    architecture,
    architectureQuery(componentProject).queryKey
  );
  // A typed key opens no scope of a person's read (`read-purpose.ts`). The picker's rows wait on
  // its lists. So the picker asks for each list it starts reading, by its key, in the commit that
  // starts reading them and before their observers enable them (`requestQueryRead`): each list is
  // the person's read, and one a background read of the same list has left out - the shell's
  // registry poll, another control's people, collaborators or components - goes at once as theirs.
  const queryClient = useQueryClient();
  useLayoutEffect(() => {
    if (readsParties) {
      requestQueryRead(queryClient, agentsQuery().queryKey);
      requestQueryRead(queryClient, usersQuery().queryKey);
    }
    if (readsCollaborators) {
      requestQueryRead(queryClient, issueCollaboratorsQuery(issueKey).queryKey);
    }
    if (readsComponents) {
      requestQueryRead(queryClient, architectureQuery(componentProject).queryKey);
    }
  }, [componentProject, issueKey, queryClient, readsCollaborators, readsComponents, readsParties]);
  // The rows whose source is a list rather than the query: the parties, the people and the
  // components, built once per answer and filtered below. A keystroke changes the query alone,
  // so it re-runs no sort of the live registry and no date of a row it already has.
  const listed = useMemo(() => {
    if (!open) return [];
    // A live list that is not current says nothing about who is absent, so no role is offered as
    // not running under it - the rule the composer's own options follow.
    const stopped = live.current
      ? stoppedRoleOptions(
          live.agents,
          collaborators.data?.agents ?? [],
          agentText,
          words.stoppedRole
        )
      : [];
    const agents: RefPickerRow[] = [];
    const roles: RefPickerRow[] = [];
    for (const option of [...mentionOptions(live.agents, agentText), ...stopped]) {
      const row = partyRow(
        option,
        delivers,
        words.sessionNames === "shown"
          ? agentText.sessionShown(option.sessionId, option.sessionTitle)
          : option.holder
      );
      if (row !== undefined) (row.kind === "agent" ? agents : roles).push(row);
    }
    const logins = new Set([
      ...(collaborators.data?.people ?? []).map((person) => person.login),
      ...(users.data ?? []).map((user) => user.login),
    ]);
    // A person's reference costs no read to draw: their login is inside the address.
    const people = [...logins].map(
      (login): RefPickerRow => ({
        detail: "",
        id: `ref-picker-person-${login}`,
        kind: "person",
        label: login,
        reference: buildDispatchReference({ kind: "person", login }),
      })
    );
    const components = (architecture.data?.components ?? []).map(
      (component): RefPickerRow => ({
        detail: component.id,
        id: `ref-picker-component-${component.id}`,
        kind: "component",
        label: component.title,
        reference: buildDispatchReference({
          id: component.id,
          kind: "component",
          project: componentProject ?? "",
        }),
      })
    );
    return [...agents, ...roles, ...people, ...components];
  }, [
    agentText,
    architecture.data,
    collaborators.data,
    componentProject,
    delivers,
    live.agents,
    live.current,
    open,
    users.data,
    words.sessionNames,
    words.stoppedRole,
  ]);

  // The parties, the people and the components are listed whole and filtered here; the hits the
  // server ranked for this query are not filtered again (`matchesQuery`).
  const holdingSearchRows = searching && (typing || search.isPlaceholderData);
  const drawn = useMemo(() => {
    if (!open || door === undefined) return [];
    if (showsRecents) {
      return readRecents(viewer.data?.login).flatMap((item): RefPickerRow[] => {
        const route = nodeRouteFromHref(item.path);
        if (route === undefined) return [];
        const kind = route.kind === "issue" ? "issue" : "document";
        if (!matchesPickerDoor(kind, door)) return [];
        const reference = buildDispatchReference(route);
        return [
          {
            detail: shortForm(route),
            id: `ref-picker-recent-${reference}`,
            kind,
            label: item.label,
            reference,
          },
        ];
      });
    }
    return rankPickerRows(
      [
        ...(searching
          ? searchRows(search.data?.results ?? []).map((row) =>
              holdingSearchRows ? { ...row, held: true } : row
            )
          : []),
        ...listed.filter((row) => matchesQuery(row, query)),
      ].filter((row) => matchesPickerDoor(row.kind, door)),
      query,
      componentProject
    );
  }, [
    componentProject,
    door,
    holdingSearchRows,
    listed,
    open,
    query,
    search.data,
    searching,
    showsRecents,
    viewer.data?.login,
  ]);
  const opened =
    openedId === undefined ? undefined : drawn.find((row) => row.id === openedId && !row.held);
  const openedParts = opened?.parts;
  const openedNode = openedParts?.kind === "blocks" ? openedParts.address : undefined;
  const openedSession = openedParts?.kind === "documents" ? openedParts.session : undefined;
  const parts = useQuery({
    enabled: openedNode !== undefined,
    queryFn: (context) => readerOf(context).getReferences(openedNode ?? "", { kind: "part_of" }),
    queryKey: ["references", "to", openedNode, "part_of"],
  });
  const documents = useQuery({
    ...agentArtifactsQuery(openedSession),
    enabled: openedSession !== undefined,
  });

  const { partsNote, rows } = useMemo((): {
    readonly partsNote: string | undefined;
    readonly rows: readonly RefPickerRow[];
  } => {
    // An opened row's parts are listed while that row is: they are its, and reached by it. Once
    // their read answers none, the list says so under them.
    if (opened === undefined || openedParts === undefined)
      return { partsNote: undefined, rows: drawn };
    const held =
      openedParts.kind === "documents"
        ? documents.data === undefined
          ? undefined
          : documentRows(documents.data)
        : parts.data === undefined
          ? undefined
          : blockRows(opened, openedParts.address, parts.data);
    return {
      partsNote: held?.length === 0 ? words.parts[openedParts.kind].none : undefined,
      rows: held === undefined ? drawn : [...drawn, ...held],
    };
  }, [documents.data, drawn, opened, openedParts, parts.data, words.parts]);

  const ordered = rows.filter((row) => !row.held);
  const active = (sameQuery ? ordered.find((row) => row.id === activeId) : undefined) ?? ordered[0];
  const hasAnswer = searching && !typing && !search.isPlaceholderData && search.data !== undefined;
  if (
    sameQuery &&
    active !== undefined &&
    active.id !== activeId &&
    (activeId !== undefined || hasAnswer)
  ) {
    setActiveId(active.id);
  }
  // A read that stands failed is said to be unreachable while it is read again, not loading
  // (`drawsFailure`, `drawsLoading`).
  const reads = [
    {
      asked: searching,
      failed: drawsFailure(search),
      pending: drawsLoading(search) || search.isPlaceholderData,
    },
    {
      asked: readsCollaborators,
      failed: drawsFailure(collaborators),
      pending: drawsLoading(collaborators),
    },
    { asked: readsUsers, failed: drawsFailure(users), pending: drawsLoading(users) },
    {
      asked: readsComponents,
      // A project with no architecture source answers 404 rather than an empty tree, which is
      // an answer and not a failure (`isSourceNotFound`).
      failed: drawsFailure(architecture) && !isSourceNotFound(architectureError),
      pending: drawsLoading(architecture),
    },
    { asked: openedNode !== undefined, failed: drawsFailure(parts), pending: drawsLoading(parts) },
    {
      asked: openedSession !== undefined,
      failed: drawsFailure(documents),
      pending: drawsLoading(documents),
    },
  ];
  const waiting =
    typing || (readsParties && live.isPending) || reads.some((read) => read.asked && read.pending);
  const searchFailure =
    wholeError === null ? undefined : apiErrorMessage(wholeError, words.states.unreachable);
  const failed = searchFailure !== undefined || reads.some((read) => read.asked && read.failed);
  const state: RefPickerState =
    ordered.length > 0 ? "rows" : waiting ? "loading" : failed ? "unreachable" : "empty";
  const parties = readsParties ? partiesState(live) : "listed";
  const closeEmptyQuery =
    open &&
    query.includes(" ") &&
    state === "empty" &&
    parties === "listed" &&
    (door === "parties" || hasAnswer);
  if (closeEmptyQuery && trigger !== undefined) setDismissed(trigger);
  const visible = open && !closeEmptyQuery;
  const selectionPending = holdingSearchRows && ordered.length === 0;

  const insertion = (row: RefPickerRow | undefined): RefPickerInsertion | undefined =>
    row === undefined || trigger === undefined ? undefined : insertionFor(row, trigger, caret);

  const pressKey = (key: string): RefPickerKeyResult => {
    if (!visible || trigger === undefined) return { action: "ignored" };
    if (key === "Escape") {
      setDismissed(trigger);
      return { action: "closed" };
    }
    if (key === "ArrowDown" || key === "ArrowUp") {
      if (ordered.length === 0) return { action: "ignored" };
      const index = ordered.findIndex((row) => row.id === active?.id);
      setActiveId(
        ordered[stepActive(index < 0 ? 0 : index, key === "ArrowDown" ? 1 : -1, ordered.length)]?.id
      );
      return { action: "moved" };
    }
    if (key === "ArrowRight" && active?.parts !== undefined) {
      setOpenedId(active.id);
      return { action: "opened-parts" };
    }
    if (key === "ArrowLeft" && openedId !== undefined) {
      setOpenedId(undefined);
      return { action: "opened-parts" };
    }
    if (key === "Enter" || key === "Tab") {
      const taken = insertion(active);
      return taken === undefined ? { action: "ignored" } : { action: "took", insertion: taken };
    }
    return { action: "ignored" };
  };

  return {
    activeId: visible ? active?.id : undefined,
    door: visible ? door : undefined,
    highlight: setActiveId,
    instruction:
      visible && door !== "parties" && rows.length === 0 && query.length < minimumLength
        ? words.instruction
        : undefined,
    open: visible,
    searchFailure,
    selectionPending,
    openParts: (id: string) => {
      const row = ordered.find((candidate) => candidate.id === id);
      if (row?.parts !== undefined) setOpenedId(row.id);
    },
    rows,
    parties,
    partsNote,
    pressKey,
    state,
    take: (id: string) => insertion(ordered.find((row) => row.id === id)),
  };
}
