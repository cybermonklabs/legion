import { snippetSegments } from "@legion/contracts/dispatch-snippet";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { withoutComments } from "@legion/proof-editor/raw-html";
import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";

import { api, apiErrorMessage, isSourceNotFound } from "../../api/client";
import { useRefusedReads } from "../../api/page-error";
import { issueCollaboratorsQuery, usersQuery, whoAmIQuery } from "../../api/queries";
import type { ArtifactWithTrees, GraphReferences, SearchResult } from "../../api/types";
import { recentReadKeys, useReadableRecents } from "../search/recents";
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
import { referenceReadKeys } from "./target-id";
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
  readonly words?: RefPickerWords;
}

export interface RefPicker {
  readonly open: boolean;
  readonly door: RefPickerDoor | undefined;
  readonly rows: readonly RefPickerRow[];
  readonly activeId: string | undefined;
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

interface PickerRow extends RefPickerRow {
  readonly hit?: SearchResult;
  readonly readKeys?: readonly QueryKey[];
}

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
  const source = textSourceOf(textSourceKind(hit.kind), hit.id, issue, hit.question_document);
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

function searchRows(hits: readonly SearchResult[], sourceKey: QueryKey): PickerRow[] {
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
    const node: PickerRow = {
      detail: shortForm(holder),
      hit,
      id: `ref-picker-${kind}-${reference}`,
      kind,
      ...hitLabel(hit),
      readKeys: [sourceKey, ...referenceReadKeys(holder)],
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
        hit,
        id: `ref-picker-${blockKind}-${blockReference}`,
        kind: blockKind,
        ...matchedWords(hit),
        readKeys: [sourceKey, ...referenceReadKeys(block)],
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

function documentRows(artifacts: readonly ArtifactWithTrees[], listKey: QueryKey): PickerRow[] {
  return artifacts.map((artifact) => {
    const route = documentRoute(artifact);
    return {
      detail: shortForm(route),
      id: `ref-picker-agent-document-${artifact.id}`,
      kind: "document",
      label: artifact.name,
      readKeys: [listKey, ...referenceReadKeys(route), ["artifact", artifact.id]],
      reference: buildDispatchReference(route),
    };
  });
}

function blockKindOf(kind: RefPickerKind): RefPickerKind {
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
  holder: PickerRow,
  address: string,
  references: GraphReferences,
  listKey: QueryKey
): PickerRow[] {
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
        hit: holder.hit,
        id: `ref-picker-block-${blockId}`,
        kind: blockKindOf(holder.kind),
        label: oneLine(markdown),
        readKeys: [listKey, ...referenceReadKeys(blockRoute), ...(holder.readKeys ?? [])],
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
  project,
  text,
  words = REF_PICKER_DEFAULT_WORDS,
}: RefPickerOptions): RefPicker {
  const client = useQueryClient();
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
    canShow,
    search,
    sourceKey,
    visibleResults,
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
  const refused = useRefusedReads();
  const canUseRow = (row: PickerRow) =>
    !refused(row.readKeys ?? referenceReadKeys(parseNodeReference(row.reference))) &&
    (row.hit === undefined || canShow(row.hit));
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
  const recents = useReadableRecents(viewer.data?.login, showsRecents);
  const readsComponents = open && door === "all" && query !== "" && componentProject !== undefined;
  const architecture = useQuery({
    ...architectureQuery(componentProject),
    enabled: readsComponents,
  });
  const collaboratorData = refused([
    issueCollaboratorsQuery(issueKey).queryKey,
    ["issue", issueKey],
  ])
    ? undefined
    : collaborators.data;
  const userData = refused([usersQuery().queryKey]) ? undefined : users.data;
  const architectureData = refused([architectureQuery(componentProject).queryKey])
    ? undefined
    : architecture.data;
  const listed = useMemo(() => {
    if (!open) return [];
    const stopped = live.current
      ? stoppedRoleOptions(
          live.agents,
          collaboratorData?.agents ?? [],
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
      ...(collaboratorData?.people ?? []).map((person) => person.login),
      ...(userData ?? []).map((user) => user.login),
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
    const components = (architectureData?.components ?? []).map(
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
    architectureData,
    collaboratorData,
    componentProject,
    delivers,
    live.agents,
    live.current,
    open,
    userData,
    words.sessionNames,
    words.stoppedRole,
  ]);

  const holdingSearchRows = searching && (typing || search.isPlaceholderData);
  const candidates = useMemo<readonly PickerRow[]>(() => {
    if (!open || door === undefined) return [];
    if (showsRecents) {
      return recents.flatMap((item): PickerRow[] => {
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
            readKeys: recentReadKeys(client, item),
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
    return [
      ...beside,
      ...rankPickerRows(
        [
          ...(searching
            ? searchRows(visibleResults, sourceKey).map((row) =>
                holdingSearchRows ? { ...row, held: true } : row
              )
            : []),
          ...listed.filter((row) => matchesQuery(row, query)),
        ].filter((row) => matchesPickerDoor(row.kind, door)),
        query,
        componentProject
      ),
    ];
  }, [
    client,
    componentProject,
    door,
    extraRows,
    holdingSearchRows,
    listed,
    open,
    query,
    recents,
    searching,
    showsRecents,
    sourceKey,
    visibleResults,
  ]);
  const drawn = candidates.filter(canUseRow);
  const opened =
    openedId === undefined ? undefined : drawn.find((row) => row.id === openedId && !row.held);
  const openedParts = opened?.parts;
  const openedNode = openedParts?.kind === "blocks" ? openedParts.address : undefined;
  const openedSession = openedParts?.kind === "documents" ? openedParts.session : undefined;
  const partsKey = ["references", "to", openedNode, "part_of"] as const;
  const parts = useQuery({
    enabled: openedNode !== undefined,
    queryFn: () => api.getReferences(openedNode ?? "", { kind: "part_of" }),
    queryKey: partsKey,
  });
  const documentsRead = agentArtifactsQuery(openedSession);
  const documents = useQuery({
    ...documentsRead,
    enabled: openedSession !== undefined,
  });
  const documentData = refused([documentsRead.queryKey]) ? undefined : documents.data;
  const partsData = refused([partsKey]) ? undefined : parts.data;
  const children =
    openedParts?.kind === "documents" && documentData !== undefined
      ? documentRows(documentData, documentsRead.queryKey)
      : opened !== undefined && openedParts?.kind === "blocks" && partsData !== undefined
        ? blockRows(opened, openedParts.address, partsData, partsKey)
        : undefined;
  const shownChildren = children?.filter(canUseRow);
  const partsNote =
    openedParts !== undefined && shownChildren?.length === 0
      ? words.parts[openedParts.kind].none
      : undefined;
  const rows = shownChildren === undefined ? drawn : [...drawn, ...shownChildren];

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

  const insertion = (row: PickerRow | undefined): RefPickerInsertion | undefined =>
    row === undefined || trigger === undefined || !canUseRow(row)
      ? undefined
      : insertionFor(row, trigger, caret);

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
    if (key === "ArrowRight" && active?.parts !== undefined && canUseRow(active)) {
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
      if (row?.parts !== undefined && canUseRow(row)) setOpenedId(row.id);
    },
    rows,
    parties,
    partsNote,
    pressKey,
    state,
    take: (id: string) => insertion(ordered.find((row) => row.id === id)),
  };
}
