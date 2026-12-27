import { DOMParser, quoteAnchor } from "@legion/proof-editor/display";
import { skipToken, useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  type Dispatch,
  type FormEvent,
  type ReactNode,
  type SetStateAction,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Link, useLocation } from "react-router-dom";

import {
  api,
  ApiError,
  type ConversationNodesPage,
  isNotOfferedYet,
  type WriteRequest,
  writeRequest,
} from "../../api/client";
import type { Body } from "../../api/paths";
import { whoAmIQuery } from "../../api/queries";
import {
  boundLoginRefusalKey,
  isBoundLoginRefusal,
  refuseBoundLogin,
} from "../../api/query-client";
import { QueryError } from "../../components/QueryError";
import { loadedEngine } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { KeptWriteNotice } from "../writes/KeptWriteNotice";
import { retriesUnderItsKey } from "../writes/keyed-write";
import { endedStopped, keptNote, useKeyedWrite } from "../writes/useKeyedWrite";

type AuthoredNode = ConversationNodesPage["nodes"][number];
type Operation = Body<"/api/v2/issues/{key}/node-operations", "post">["ops"][number];
type NodeKind = "requirement" | "check";

type SelectedAnswer = {
  source: string;
  quote: string;
  occurrence: number;
  answerAt: string;
  choice?: number;
};
type Draft = { selected: SelectedAnswer; kind: NodeKind; login: string };

const sourceAttribute = "data-conversation-answer-source";
const button =
  "rounded border border-current/20 px-2 py-1 font-medium hover:bg-current/5 focus-visible:outline";
const input = "min-w-0 w-full rounded border border-current/20 bg-transparent p-2";
const emptyNodes: readonly AuthoredNode[] = [];

interface AuthoredReads {
  login: string | undefined;
  nodes: readonly AuthoredNode[];
  maySettle: boolean;
  mayWrite: boolean;
  error: Error | null;
  more: (() => void) | undefined;
  fetchingMore: boolean;
  waiting: boolean;
}

function useAuthoredNodes(
  issue: string,
  enabled = true,
  kind?: NodeKind,
  ancestors = false
): AuthoredReads {
  const identity = useQuery(whoAmIQuery());
  const login = identity.data?.login;
  const client = useQueryClient();
  const refusal = useQuery<number>({
    queryKey: boundLoginRefusalKey(login),
    queryFn: skipToken,
  });
  const refusedLogin = refusal.data === identity.dataUpdatedAt;
  const query = useInfiniteQuery({
    queryKey: ["conversation-nodes", issue, kind, ancestors, login],
    queryFn: async ({ pageParam, signal }) => {
      try {
        return await api.listConversationNodes(
          issue,
          { after: pageParam, ...(kind === undefined ? {} : { kind }), ancestors },
          signal,
          login
        );
      } catch (error) {
        if (isBoundLoginRefusal(error)) void refuseBoundLogin(client, login);
        throw error;
      }
    },
    initialPageParam: "",
    getNextPageParam: (page) => page.next || undefined,
    enabled: enabled && identity.isSuccess && !refusedLogin,
    retry: false,
  });
  const denied =
    refusedLogin ||
    isBoundLoginRefusal(query.error) ||
    (query.error instanceof ApiError && [401, 403, 404].includes(query.error.status));
  const pages = denied ? undefined : query.data?.pages;
  const page = pages?.[0];
  return {
    login: denied ? undefined : login,
    nodes: pages?.flatMap((held) => held.nodes) ?? emptyNodes,
    maySettle: page?.may_settle === true,
    mayWrite: login !== undefined && page?.may_write === true,
    error: query.isError && !isNotOfferedYet(query.error) ? query.error : null,
    more:
      !denied && query.hasNextPage
        ? () => void query.fetchNextPage({ cancelRefetch: false })
        : undefined,
    fetchingMore: query.isFetching,
    waiting: query.isPending,
  };
}

function withinAnswer(host: HTMLElement, selection: Selection | null): SelectedAnswer | null {
  if (selection === null || selection.isCollapsed || selection.rangeCount !== 1) return null;
  const range = selection.getRangeAt(0);
  const start = range.startContainer;
  const answer = (start instanceof Element ? start : start.parentElement)?.closest(
    `[${sourceAttribute}]`
  );
  if (
    answer === undefined ||
    answer === null ||
    !host.contains(answer) ||
    !answer.contains(range.endContainer)
  ) {
    return null;
  }
  const source = answer.getAttribute(sourceAttribute);
  const answerAt = answer.getAttribute("data-conversation-answer-at");
  const choice = answer.getAttribute("data-conversation-answer-choice");
  const engine = loadedEngine();
  if (source === null || answerAt === null || engine === undefined) return null;
  const from = { node: start, offset: range.startOffset, pos: undefined as number | undefined };
  const to = {
    node: range.endContainer,
    offset: range.endOffset,
    pos: undefined as number | undefined,
  };
  const document = DOMParser.fromSchema(engine.schema).parse(answer, {
    findPositions: [from, to],
    preserveWhitespace: "full",
  });
  if (from.pos === undefined || to.pos === undefined) return null;
  const anchor = quoteAnchor(document, from.pos, to.pos, "plain");
  if (anchor === undefined || new TextEncoder().encode(anchor.quote).length > 4096) {
    return null;
  }
  return {
    source,
    ...anchor,
    answerAt,
    ...(choice === null ? {} : { choice: Number(choice) }),
  };
}

type Authoring = AuthoredReads & {
  issue: string;
  selected: SelectedAnswer | null;
  draft: Draft | null;
  setDraft: Dispatch<SetStateAction<Draft | null>>;
  mountAnswer: (id: string) => () => void;
};

const context = createContext<Authoring | null>(null);

export function ConversationAuthoring({
  children,
  issue,
  closed,
  visible = true,
}: {
  children: ReactNode;
  issue: string;
  closed: boolean;
  visible?: boolean;
}): ReactNode {
  const reads = useAuthoredNodes(issue, visible);
  const [picked, setPicked] = useState<{
    login: string | undefined;
    answer: SelectedAnswer | null;
  }>();
  const [draft, setDraft] = useState<Draft | null>(null);
  const body = useRef<HTMLDivElement>(null);
  const mayWrite = reads.mayWrite && !closed;
  const [answerMounts, setAnswerMounts] = useState<ReadonlyMap<string, number>>(new Map());
  const mountAnswer = useCallback((id: string) => {
    const count = (delta: number) =>
      setAnswerMounts((previous) => {
        const next = new Map(previous);
        const held = (next.get(id) ?? 0) + delta;
        if (held > 0) next.set(id, held);
        else next.delete(id);
        return next;
      });
    count(1);
    return () => count(-1);
  }, []);
  useEffect(() => {
    if (!visible || !mayWrite) return;
    const read = () => {
      const next =
        body.current === null ? null : withinAnswer(body.current, document.getSelection());
      setPicked((held) =>
        held?.login === reads.login &&
        held?.answer?.quote === next?.quote &&
        held?.answer?.source === next?.source &&
        held?.answer?.occurrence === next?.occurrence &&
        held?.answer?.answerAt === next?.answerAt &&
        held?.answer?.choice === next?.choice
          ? held
          : { login: reads.login, answer: next }
      );
    };
    document.addEventListener("selectionchange", read);
    return () => document.removeEventListener("selectionchange", read);
  }, [visible, mayWrite, reads.login]);
  const held: Authoring = {
    ...reads,
    issue,
    selected: picked?.login === reads.login ? (picked?.answer ?? null) : null,
    draft: draft?.login === reads.login ? draft : null,
    setDraft,
    mountAnswer,
    mayWrite,
    maySettle: reads.maySettle && !closed,
  };
  const requirements = new Set(
    held.nodes.filter((node) => node.kind === "requirement").map((node) => node.id)
  );
  const other = held.nodes.filter((node) => {
    const parent = node.parent;
    if (parent === null || parent.removed) return true;
    if (parent.kind === "ask") return !answerMounts.has(parent.id);
    return parent.kind !== "requirement" || !requirements.has(parent.id);
  });
  return (
    <context.Provider value={held}>
      <div className="contents" ref={body}>
        {children}
        {other.length === 0 ? null : (
          <section className="mt-4 border-t pt-3" aria-label="Other authored nodes">
            <ConversationRows rows={other} held={held} showSource />
          </section>
        )}
        {reads.error === null ? null : (
          <p role="alert">Could not read authored nodes. {reads.error.message}</p>
        )}
        {reads.more === undefined ? null : (
          <button className={button} onClick={reads.more} type="button">
            Load more authored nodes
          </button>
        )}
      </div>
    </context.Provider>
  );
}

export function ConversationAnswerWords({
  children,
  id,
  eligible,
  answerAt,
}: {
  children: ReactNode;
  id: string;
  eligible: boolean;
  answerAt?: string | undefined;
}): ReactNode {
  const held = useContext(context);
  const mountAnswer = held?.mountAnswer;
  useLayoutEffect(() => mountAnswer?.(id), [mountAnswer, id]);
  if (held === null) return children;
  const source = `dispatch://${held.issue}/ask/${id}`;
  const selected =
    held.selected?.source === source && eligible && held.mayWrite ? held.selected : null;
  const draft = held.draft?.selected.source === source ? held.draft : null;
  const placed = held.nodes.filter(
    (node) => node.parent?.kind === "ask" && node.parent.id === id && !node.parent.removed
  );
  const begin = (kind: NodeKind) => {
    if (selected !== null && held.login !== undefined)
      held.setDraft({ kind, selected, login: held.login });
  };
  return (
    <>
      <div
        {...(eligible
          ? { [sourceAttribute]: source, "data-conversation-answer-at": answerAt }
          : {})}
      >
        {children}
      </div>
      {selected === null || draft !== null ? null : (
        <div
          className="mt-2 flex flex-wrap gap-2"
          aria-label="Author from selected words"
          role="group"
          onPointerDown={(event) => event.preventDefault()}
        >
          <button className={button} onClick={() => begin("requirement")} type="button">
            Make a requirement from these words
          </button>
          <button className={button} onClick={() => begin("check")} type="button">
            Make a check from these words
          </button>
        </div>
      )}
      {draft === null ? null : <AuthoringForm draft={draft} held={held} />}
      <ConversationRows rows={placed} held={held} />
    </>
  );
}

export function ConversationChoiceWords({
  children,
  id,
  at,
  choice,
}: {
  children: ReactNode;
  id: string;
  at: string;
  choice: number;
}): ReactNode {
  const held = useContext(context);
  return held === null ? (
    children
  ) : (
    <span
      data-conversation-answer-source={`dispatch://${held.issue}/ask/${id}`}
      data-conversation-answer-at={at}
      data-conversation-answer-choice={choice}
    >
      {children}
    </span>
  );
}

type AuthoringSend = { request: WriteRequest; login: string; label: string };

function useAuthoringWrite(issue: string, target: string, saved: () => void) {
  const query = useQueryClient();
  const finish = useCallback(async () => {
    await query.invalidateQueries({ queryKey: ["conversation-nodes", issue] });
    saved();
  }, [issue, query, saved]);
  const write = useKeyedWrite({
    issue,
    label: (send: AuthoringSend) => send.label,
    login: (send) => send.login,
    onError: (error) =>
      error instanceof ApiError && error.code === "NODE_CHANGED"
        ? query.invalidateQueries({ queryKey: ["conversation-nodes", issue] })
        : undefined,
    request: (send) => send.request,
    subject: () => target,
    drawnFor: target,
    onKeptSuccess: () => {
      void query.invalidateQueries({ queryKey: ["conversation-nodes", issue] });
    },
    target: () => target,
    onSuccess: (answer) => (answer === null ? undefined : finish()),
  });

  return { ...write, submit: write.mutate };
}

function AuthoringWriteNotice({
  write,
}: {
  write: ReturnType<typeof useAuthoringWrite>;
}): ReactNode {
  if (write.error !== null) {
    return (
      <QueryError
        message={write.error.message}
        onRetry={endedStopped(write) && retriesUnderItsKey(write.error) ? write.retry : undefined}
      />
    );
  }
  const kept = write.kept;
  return kept === undefined ? null : (
    <KeptWriteNotice
      alert={kept.alert}
      message={keptNote(kept, "authoring change", "saved")}
      onDiscard={kept.discard}
      onRetry={kept.retry}
    />
  );
}

function AuthoringForm({ draft, held }: { draft: Draft; held: Authoring }): ReactNode {
  const { setDraft } = held;
  const saved = useCallback(
    () => setDraft((current) => (current === draft ? null : current)),
    [draft, setDraft]
  );
  const write = useAuthoringWrite(held.issue, `conversation-create:${held.issue}`, saved);
  const words = useRef<HTMLTextAreaElement>(null);
  useEffect(() => words.current?.focus(), []);
  const [text, setText] = useState(draft.selected.quote);
  const [control, setControl] = useState("");
  const [serves, setServes] = useState<string[]>([]);
  const check = draft.kind === "check";
  const eligibility = useAuthoredNodes(held.issue, check, "requirement", true);
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (
      write.isPending ||
      text.trim() === "" ||
      (check && (control.trim() === "" || serves.length === 0))
    )
      return;
    const operation: Operation = {
      op: "create",
      kind: draft.kind,
      text,
      under: draft.selected.source,
      selection: {
        quote: draft.selected.quote,
        occurrence: draft.selected.occurrence,
        answer_at: draft.selected.answerAt,
        ...(draft.selected.choice === undefined ? {} : { choice: draft.selected.choice }),
      },
      ...(check ? { serves, fields: { negative_control: control } } : {}),
    };
    write.submit({
      login: draft.login,
      label: `Create ${draft.kind}`,
      request: writeRequest(
        "post",
        "/api/v2/issues/{key}/node-operations",
        { key: held.issue },
        {
          ops: [operation],
        }
      ),
    });
  };
  return (
    <form className="my-2 grid gap-2 border-l pl-3" onSubmit={submit}>
      <label>
        {check ? "Check" : "Requirement"}
        <textarea
          ref={words}
          className={input}
          disabled={write.isPending}
          onChange={(event) => setText(event.target.value)}
          required
          value={text}
        />
      </label>
      {check ? (
        <>
          <label>
            Requirements this check serves
            <select
              className={input}
              disabled={write.isPending}
              multiple
              onChange={(event) =>
                setServes([...event.target.selectedOptions].map((option) => option.value))
              }
              required
              value={serves}
            >
              {eligibility.nodes
                .filter((node) => node.ref !== undefined)
                .map((node) => (
                  <option key={node.id} value={node.ref}>
                    {node.text}
                  </option>
                ))}
            </select>
          </label>
          {eligibility.error === null ? null : <p role="alert">{eligibility.error.message}</p>}
          {eligibility.more === undefined ? null : (
            <button className={button} onClick={eligibility.more} type="button">
              Load more eligible requirements
            </button>
          )}
          <label>
            Negative control
            <textarea
              className={input}
              disabled={write.isPending}
              onChange={(event) => setControl(event.target.value)}
              required
              value={control}
            />
          </label>
        </>
      ) : null}
      <div className="flex flex-wrap gap-2">
        <button className={button} disabled={write.isPending} type="submit">
          {check ? "Create check" : "Create requirement"}
        </button>
        <button
          className={button}
          disabled={write.isPending}
          onClick={() => held.setDraft(null)}
          type="button"
        >
          Cancel
        </button>
      </div>
      <AuthoringWriteNotice write={write} />
    </form>
  );
}

function orderOf(first: AuthoredNode, second: AuthoredNode): number {
  const a = first.fields?.rank ?? "";
  const b = second.fields?.rank ?? "";
  return a < b ? -1 : a > b ? 1 : first.id.localeCompare(second.id);
}

function ConversationRows({
  rows,
  held,
  showSource = false,
}: {
  rows: readonly AuthoredNode[];
  held: Authoring;
  showSource?: boolean;
}): ReactNode {
  return rows.length === 0 ? null : (
    <ul className="mt-2 space-y-1 border-l pl-3" aria-label="Authored nodes">
      {[...rows].sort(orderOf).map((node) => (
        <ConversationRow
          held={held}
          key={`${held.login ?? ""}:${node.id}`}
          node={node}
          showSource={showSource}
        />
      ))}
    </ul>
  );
}

function ConversationRow({
  node,
  held,
  showSource,
}: {
  node: AuthoredNode;
  held: Authoring;
  showSource: boolean;
}): ReactNode {
  const [edited, setEdited] = useState<{
    text: string;
    control: string;
    revision: string | undefined;
  } | null>(null);
  const editing = edited !== null;
  const words = useRef<HTMLTextAreaElement>(null);
  useEffect(() => {
    if (editing) words.current?.focus();
  }, [editing]);
  const saved = useCallback(() => setEdited(null), []);
  const write = useAuthoringWrite(held.issue, `conversation-row:${held.issue}:${node.id}`, saved);
  const run = (label: string, request: WriteRequest) => {
    if (held.login !== undefined) write.submit({ login: held.login, label, request });
  };
  const when = node.fields?.when;
  const controlRequired = node.kind === "check" && (!when || when === "before_merge");
  const reference = node.ref;
  const submit = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (edited === null || reference === undefined) return;
    const target = {
      node: reference,
      ...(edited.revision === undefined ? {} : { revision: edited.revision }),
    };
    const ops: Operation[] = [{ op: "text", text: edited.text, ...target }];
    if (node.kind === "check" && edited.control !== (node.fields?.negative_control ?? "")) {
      ops.push({
        op: "set",
        fields: { negative_control: edited.control.trim() === "" ? null : edited.control },
        ...target,
      });
    }
    run(
      `Edit ${node.kind}`,
      writeRequest(
        "post",
        "/api/v2/issues/{key}/node-operations",
        {
          key: held.issue,
        },
        { ops }
      )
    );
  };
  return (
    <li
      className="break-words py-1"
      data-authored-id={node.id}
      data-authored-state={node.state}
      id={`authored-${node.id}`}
    >
      <p className="text-xs text-current/75">
        {node.kind === "check" ? "Check" : "Requirement"} ·{" "}
        {node.state === "proposed" ? "Proposed" : "Settled"}
      </p>
      {edited === null ? (
        <p className="whitespace-pre-wrap">{node.text}</p>
      ) : (
        <form className="grid gap-2" onSubmit={submit}>
          <label>
            Edit {node.kind}
            <textarea
              ref={words}
              className={input}
              disabled={write.isPending}
              onChange={(event) => setEdited({ ...edited, text: event.target.value })}
              required
              value={edited.text}
            />
          </label>
          {node.kind === "check" ? (
            <label>
              Negative control
              <textarea
                className={input}
                disabled={write.isPending}
                onChange={(event) => setEdited({ ...edited, control: event.target.value })}
                required={controlRequired}
                value={edited.control}
              />
            </label>
          ) : null}
          <div className="flex gap-2">
            <button className={button} disabled={write.isPending} type="submit">
              Save edit
            </button>
            <button
              className={button}
              disabled={write.isPending}
              onClick={() => setEdited(null)}
              type="button"
            >
              Cancel edit
            </button>
          </div>
        </form>
      )}
      {node.fields?.negative_control === undefined ? null : (
        <p>Negative control · {node.fields.negative_control}</p>
      )}
      {showSource ? (
        <SourceLink issue={held.issue} node={node} />
      ) : node.parent?.removed ? (
        <p>Source removed</p>
      ) : null}
      {held.mayWrite && edited === null && reference !== undefined ? (
        <div
          aria-label={`Actions for ${node.kind}`}
          className="my-1 flex flex-wrap gap-2"
          role="group"
        >
          {held.maySettle ? (
            <button
              className={button}
              disabled={write.isPending}
              onClick={() => {
                const revision = node.revision;
                if (!revision) return;
                const params = { key: held.issue, id: reference };
                if (node.state === "proposed") {
                  run(
                    `Accept ${node.kind}`,
                    writeRequest("post", "/api/v1/issues/{key}/nodes/{id}/settle", params, {
                      revision,
                    })
                  );
                } else {
                  run(
                    `Reopen ${node.kind}`,
                    writeRequest("post", "/api/v1/issues/{key}/nodes/{id}/state", params, {
                      state: "proposed",
                      revision,
                    })
                  );
                }
              }}
              type="button"
            >
              {node.state === "proposed" ? "Accept" : "Reopen"}
            </button>
          ) : null}
          <button
            className={button}
            disabled={write.isPending}
            onClick={() =>
              setEdited({
                text: node.text ?? "",
                control: node.fields?.negative_control ?? "",
                revision: node.revision,
              })
            }
            type="button"
          >
            Edit
          </button>
          {node.state !== "proposed" ? null : (
            <button
              className={button}
              disabled={write.isPending}
              onClick={() => {
                const op: Operation = {
                  op: "delete",
                  node: reference,
                  ...(node.revision === undefined ? {} : { revision: node.revision }),
                };
                run(
                  `Reject ${node.kind}`,
                  writeRequest(
                    "post",
                    "/api/v2/issues/{key}/node-operations",
                    {
                      key: held.issue,
                    },
                    { ops: [op] }
                  )
                );
              }}
              type="button"
            >
              Reject
            </button>
          )}
        </div>
      ) : null}
      {held.mayWrite ? <AuthoringWriteNotice write={write} /> : null}
      {node.kind !== "requirement" ? null : (
        <ConversationRows
          held={held}
          rows={held.nodes.filter(
            (child) => child.parent?.id === node.id && child.parent.kind === "requirement"
          )}
        />
      )}
    </li>
  );
}

export function AuthoredConversationProjection({
  children,
  issue,
  kind,
  visible = true,
}: {
  children?: (hasAuthoredContent: boolean) => ReactNode;
  issue: string;
  kind: NodeKind;
  visible?: boolean;
}): ReactNode {
  const { nodes, error, more, fetchingMore, waiting } = useAuthoredNodes(issue, visible, kind);
  const requirements = useAuthoredNodes(
    issue,
    visible && kind === "check" && nodes.length > 0,
    "requirement",
    true
  );
  const { hash } = useLocation();
  const target = visible ? /^#authored-projection-([a-f0-9-]{36})$/i.exec(hash)?.[1] : undefined;
  const reached =
    target !== undefined && nodes.some((node) => node.id === target && node.kind === kind);
  const landed = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (target === undefined) {
      landed.current = undefined;
    } else if (reached && landed.current !== target) {
      const row = document.getElementById(`authored-projection-${target}`);
      if (row !== null) {
        row.scrollIntoView({ block: "nearest" });
        landed.current = target;
      }
    } else if (!reached && error === null && !fetchingMore) {
      more?.();
    }
  }, [target, reached, error, fetchingMore, more]);
  const drawn = nodes.filter((node) => node.kind === kind);
  const hasAuthoredContent = visible && drawn.length > 0;
  const show = visible && (hasAuthoredContent || error !== null || more !== undefined);
  return (
    <>
      {show ? (
        <section
          className="mb-4 min-w-0 space-y-2"
          aria-label={kind === "requirement" ? "Authored requirements" : "Authored checks"}
        >
          <ul className="space-y-2">
            {[...drawn].sort(orderOf).map((node) => (
              <li
                className="break-words"
                data-projected-authored-id={node.id}
                id={`authored-projection-${node.id}`}
                key={node.id}
              >
                <p className="whitespace-pre-wrap">{node.text}</p>
                <p>{node.state === "proposed" ? "Proposed" : "Settled"}</p>
                <SourceLink issue={issue} node={node} />
                {node.fields?.negative_control === undefined ? null : (
                  <p>Negative control · {node.fields.negative_control}</p>
                )}
                {(node.serves ?? []).map((ref) => {
                  const requirement = requirements.nodes.find((one) => one.ref === ref);
                  return (
                    <p key={ref}>
                      Serves · {requirement?.text ?? ref}
                      {node.removed_serves?.includes(ref) ? " (removed)" : ""}
                    </p>
                  );
                })}
              </li>
            ))}
          </ul>
          {error === null ? null : (
            <p role="alert">Could not read authored nodes. {error.message}</p>
          )}
          {more === undefined ? null : (
            <button className={button} type="button" onClick={more}>
              Load more authored nodes
            </button>
          )}
        </section>
      ) : null}
      {children?.(hasAuthoredContent || (visible && (waiting || error !== null)))}
    </>
  );
}

export function SourceLink({
  issue,
  node,
}: {
  issue: string;
  node: Pick<AuthoredNode, "id" | "parent">;
}): ReactNode {
  const parent = node.parent;
  if (parent == null) return null;
  if (parent.removed) return <p>Source removed</p>;
  const kind = parent.kind;
  if (kind === "requirement") {
    const href = buildIssuePath({ key: parent.issue_key ?? issue, kind: "spec" });
    return (
      <Link className="underline" to={`${href}#authored-projection-${parent.id}`}>
        Open source requirement
      </Link>
    );
  }
  if (kind !== "ask" && kind !== "comment" && kind !== "message") return null;
  const owner =
    /^dispatch:\/\/([A-Z][A-Z0-9]*-[0-9]+)\/(?:ask|comment|message)\//.exec(
      parent.ref ?? ""
    )?.[1] ?? issue;
  const href = buildIssuePath({ key: owner, kind, id: parent.id });
  return (
    <Link
      className="inline-flex min-h-10 items-center underline"
      to={`${href}#authored-${node.id}`}
    >
      Open source {kind === "ask" ? "answer" : kind}
    </Link>
  );
}
