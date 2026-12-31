import { snippetSegments } from "@legion/contracts/dispatch-snippet";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { withoutComments } from "@legion/proof-editor/raw-html";
import { useQuery } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";

import { api, apiErrorMessage, isSourceNotFound } from "../../api/client";
import { issueCollaboratorsQuery, usersQuery, whoAmIQuery } from "../../api/queries";
import type { ArtifactWithTrees, GraphReferences, SearchResult } from "../../api/types";
import { readRecents } from "../search/recents";
import { searchResultKind, stepActive } from "../search/search-model";
import { useTieredSearch } from "../search/useTieredSearch";
import { useCachedAgentText } from "./AgentName";
import { useAgentRows } from "./agent-registry";
import { withBlock } from "./block-reference";
import { headRefs } from "./head-refs";
import { partyOfAddress } from "./party-mention";
import { type MentionOption, mentionOptions, stoppedRoleOptions } from "./party-options";
import {
  insertionFor,
  matchesPickerDoor,
  matchesQuery,
  REF_PICKER_DEFAULT_WORDS,
  REF_PICKER_DOORS,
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
import { excerptSource, textSourceKind, textSourceOf } from "./text-references";
import { bodyWordsOf } from "./tree-fragment";

export { KEYSTROKE_DEBOUNCE_MS as SEARCH_DEBOUNCE_MS } from "../search/useTieredSearch";

const NO_ROWS: readonly RefPickerRow[] = [];

export interface RefPickerOptions {
  readonly text: string;
  readonly caret: number;
  readonly extraRows?: readonly RefPickerRow[];
  readonly delivers?: boolean;
  readonly doors?: readonly RefPickerDoor[];
  readonly issueKey?: string;
  readonly project?: string;
  readonly enabled?: boolean;
  readonly links?: RefPickerLinks;
  readonly onDatePick?: (range: Pick<RefPickerInsertion, "start" | "end" | "trigger">) => boolean;
  readonly words?: RefPickerWords;
}

export interface RefPicker {
  readonly open: boolean;
  readonly door: RefPickerDoor | undefined;
  readonly rows: readonly RefPickerRow[];
  readonly activeId: string | undefined;
  readonly arrowMoves: number;
  readonly state: RefPickerState;
  readonly searchFailure?: string;
  readonly selectionPending: boolean;
  readonly parties: RefPickerParties;
  readonly instruction: string | undefined;
  readonly partsNote: string | undefined;
  readonly pressKey: (key: string) => RefPickerKeyResult;
  readonly take: (id: string) => RefPickerInsertion | undefined;
  readonly highlight: (id: string) => void;
  readonly openParts: (id: string) => void;
}

const DATE_OPTION: RefPickerRow = {
  detail: "",
  id: "ref-picker-date",
  kind: "date",
  label: "Date",
  reference: "",
};

function oneLine(text: string): string {
  return headRefs(text.replace(/\s+/gu, " ").trim(), REF_PICKER_TEXT_MAX, "…");
}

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
  const source = textSourceOf(
    textSourceKind(hit.kind),
    hit.id,
    issue,
    hit.question_document,
    hit.author?.kind
  );
  if (tree === undefined) return { label };
  const taskComments = cutScope(hit.snippet_tree_task_comments ?? []);
  return { label, prose: { markdown, source, taskComments, tree } };
}

function hitLabel(hit: SearchResult): Pick<RefPickerRow, "label" | "prose"> {
  const named =
    hit.kind === "issue" && hit.owner.kind === "issue"
      ? hit.owner.title
      : hit.kind === "document"
        ? (hit.artifact?.name ?? (hit.owner.kind === "document" ? hit.owner.name : hit.owner.title))
        : undefined;
  return named === undefined ? matchedWords(hit) : { label: named };
}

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

function partyRow(
  option: MentionOption,
  delivers: boolean,
  named: string
): RefPickerRow | undefined {
  const party = partyOfAddress(option.target);
  if (delivers && party === undefined) return undefined;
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

function blockKindOf(kind: RefPickerRow["kind"]): RefPickerKind {
  if (kind === "ask") return "ask-part";
  if (kind === "comment") return "comment-block";
  if (kind === "message") return "message-block";
  return "document-block";
}

function blockDetail(
  holder: Pick<RefPickerRow, "kind" | "label">,
  block: DispatchReferenceRoute
): string {
  return holder.kind === "document" ? `${holder.label} · ${shortForm(block)}` : shortForm(block);
}

function blockRows(
  holder: Pick<RefPickerRow, "kind" | "label">,
  address: string,
  references: GraphReferences
): RefPickerRow[] {
  const route = parseNodeReference(address);
  if (route === undefined) return [];
  return (references.edges ?? []).flatMap((edge) => {
    const blockId = edge.node.block_id;
    if (edge.kind !== "part_of" || edge.node.kind !== "block" || blockId === undefined) return [];
    const blockRoute = withBlock(route, blockId);
    if (blockRoute === undefined) return [];
    const markdown = edge.excerpt?.text ?? "";
    const tree = edge.excerpt?.text_tree;
    const source = excerptSource(edge.node);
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

function partiesState(live: {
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

export function useRefPicker({
  caret,
  delivers = false,
  extraRows = NO_ROWS,
  doors = REF_PICKER_DOORS,
  enabled = true,
  issueKey,
  links = "markdown",
  onDatePick,
  project,
  text,
  words = REF_PICKER_DEFAULT_WORDS,
}: RefPickerOptions): RefPicker {
  const trigger = enabled ? readTrigger(text, caret, links, doors) : undefined;
  const [dismissed, setDismissed] = useState<RefPickerTrigger | undefined>(undefined);
  const dismissedHere =
    dismissed !== undefined &&
    trigger?.start === dismissed.start &&
    trigger.chars === dismissed.chars;
  if (dismissed !== undefined && !dismissedHere) setDismissed(undefined);
  const open = trigger !== undefined && !dismissedHere;
  const query = open ? trigger.query : "";
  const [activeId, setActiveId] = useState<string | undefined>(undefined);
  const [arrowMoves, setArrowMoves] = useState(0);
  const [selectionQuery, setSelectionQuery] = useState(query);
  const sameQuery = selectionQuery === query;
  if (!sameQuery) {
    setSelectionQuery(query);
    setActiveId(undefined);
  }
  const [openedId, setOpenedId] = useState<string | undefined>(undefined);
  if (!open && activeId !== undefined) setActiveId(undefined);
  if (!open && openedId !== undefined) setOpenedId(undefined);
  const standing = open ? `${trigger.chars}@${trigger.start}` : undefined;
  const [stretch, setStretch] = useState({ count: 0, standing });
  if (stretch.standing !== standing) setStretch({ count: stretch.count + 1, standing });

  const door = trigger?.door;
  const offersDate =
    onDatePick !== undefined &&
    door === "parties" &&
    trigger?.inAddress === false &&
    "date".startsWith(query.toLowerCase());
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
  const listed = useMemo(() => {
    if (!open) return [];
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
    const beside = rankPickerRows(
      extraRows.filter((row) => matchesQuery(row, query) && matchesPickerDoor(row.kind, door)),
      query,
      componentProject
    ).slice(0, REF_PICKER_SEARCH_LIMIT);
    const matching = [
      ...(searching
        ? searchRows(search.data?.results ?? []).map((row) =>
            holdingSearchRows ? { ...row, held: true } : row
          )
        : []),
      ...listed.filter((row) => matchesQuery(row, query)),
    ].filter((row) => matchesPickerDoor(row.kind, door));
    if (offersDate) matching.push(DATE_OPTION);
    return [...beside, ...rankPickerRows(matching, query, componentProject)];
  }, [
    componentProject,
    door,
    extraRows,
    holdingSearchRows,
    listed,
    offersDate,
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
    queryFn: () => api.getReferences(openedNode ?? "", { kind: "part_of" }),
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
  const reads = [
    {
      asked: searching,
      failed: search.isError,
      pending: search.isPending || search.isPlaceholderData,
    },
    { asked: readsCollaborators, failed: collaborators.isError, pending: collaborators.isPending },
    { asked: readsUsers, failed: users.isError, pending: users.isPending },
    {
      asked: readsComponents,
      failed: architecture.isError && !isSourceNotFound(architecture.error),
      pending: architecture.isPending,
    },
    { asked: openedNode !== undefined, failed: parts.isError, pending: parts.isPending },
    {
      asked: openedSession !== undefined,
      failed: documents.isError,
      pending: documents.isPending,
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

  const pick = (row: RefPickerRow | undefined): RefPickerKeyResult => {
    if (row === undefined || trigger === undefined) return { action: "ignored" };
    if (row.kind !== "date")
      return { action: "took", insertion: insertionFor(row, trigger, caret) };
    const range = { end: caret, start: trigger.start, trigger: text.slice(trigger.start, caret) };
    if (onDatePick?.(range) !== true) return { action: "ignored" };
    setDismissed(trigger);
    return { action: "opened-date" };
  };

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
      setArrowMoves((count) => count + 1);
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
    if (key === "Enter" || key === "Tab") return pick(active);
    return { action: "ignored" };
  };

  return {
    activeId: visible ? active?.id : undefined,
    arrowMoves,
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
    take: (id: string) => {
      const result = pick(ordered.find((row) => row.id === id));
      return result.action === "took" ? result.insertion : undefined;
    },
  };
}
