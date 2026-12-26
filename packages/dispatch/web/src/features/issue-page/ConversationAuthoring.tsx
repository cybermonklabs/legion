import { hashKey, useInfiniteQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  type FormEvent,
  type ReactNode,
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
  type WriteBounds,
  writeRequest,
} from "../../api/client";
import type { Body } from "../../api/paths";
import { buildIssuePath } from "../refs/page-routes";
import { retriesUnderItsKey } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { isLive, signedInLogin, useWrites } from "../writes/write-store";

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
type Draft = { selected: SelectedAnswer; kind: NodeKind };

const sourceAttribute = "data-conversation-answer-source";
const button =
  "rounded border border-current/20 px-2 py-1 font-medium hover:bg-current/5 focus-visible:outline";
const input = "min-w-0 w-full rounded border border-current/20 bg-transparent p-2";
const emptyNodes: readonly AuthoredNode[] = [];

interface AuthoredReads {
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
  const query = useInfiniteQuery({
    queryKey: ["conversation-nodes", issue, kind, ancestors],
    queryFn: ({ pageParam, signal }) =>
      api.listConversationNodes(
        issue,
        { after: pageParam, ...(kind === undefined ? {} : { kind }), ancestors },
        signal
      ),
    initialPageParam: "",
    getNextPageParam: (page) => page.next || undefined,
    enabled,
    retry: false,
  });
  const page = query.data?.pages[0];
  return {
    nodes: query.data?.pages.flatMap((held) => held.nodes) ?? emptyNodes,
    maySettle: page?.may_settle === true,
    mayWrite: page?.may_write === true,
    error: query.isError && !isNotOfferedYet(query.error) ? query.error : null,
    more: query.hasNextPage ? () => void query.fetchNextPage({ cancelRefetch: false }) : undefined,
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
  const raw = range.toString();
  const quote = raw.trim();
  if (
    source === null ||
    answerAt === null ||
    quote === "" ||
    new TextEncoder().encode(quote).length > 4096
  )
    return null;
  const before = range.cloneRange();
  before.selectNodeContents(answer);
  before.setEnd(start, range.startOffset);
  const offset = before.toString().length + raw.length - raw.trimStart().length;
  const body = answer.textContent ?? "";
  // Use the text position selected in this answer even when it contains the same phrase twice.
  if (body.slice(offset, offset + quote.length) !== quote) return null;
  let occurrence = 0;
  for (let at = body.indexOf(quote); at >= 0 && at < offset; at = body.indexOf(quote, at + 1)) {
    occurrence++;
  }
  return {
    source,
    quote,
    occurrence,
    answerAt,
    ...(choice === null ? {} : { choice: Number(choice) }),
  };
}

type Authoring = AuthoredReads & {
  issue: string;
  selected: SelectedAnswer | null;
  draft: Draft | null;
  setDraft: (draft: Draft | null) => void;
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
  const [selected, setSelected] = useState<SelectedAnswer | null>(null);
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
      setSelected((held) =>
        held?.quote === next?.quote &&
        held?.source === next?.source &&
        held?.occurrence === next?.occurrence &&
        held?.answerAt === next?.answerAt &&
        held?.choice === next?.choice
          ? held
          : next
      );
    };
    document.addEventListener("selectionchange", read);
    return () => document.removeEventListener("selectionchange", read);
  }, [visible, mayWrite]);
  const held: Authoring = {
    ...reads,
    issue,
    selected,
    draft,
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
    if (selected !== null) held.setDraft({ kind, selected });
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

function useAuthoringWrite(issue: string) {
  const query = useQueryClient();
  const previous = useRef<{ signature: string; key: string } | undefined>(undefined);
  return useMutation({
    mutationFn: ({
      signature,
      send,
    }: {
      signature: string;
      send: (bounds: WriteBounds) => Promise<unknown>;
    }) => {
      if (previous.current?.signature !== signature)
        previous.current = { signature, key: crypto.randomUUID() };
      return send({ key: previous.current.key });
    },
    onSuccess: async () => {
      previous.current = undefined;
      await query.invalidateQueries({ queryKey: ["conversation-nodes", issue] });
    },
    onError: async (error) => {
      if (error instanceof ApiError && error.code === "NODE_CHANGED") {
        previous.current = undefined;
        await query.invalidateQueries({ queryKey: ["conversation-nodes", issue] });
      }
    },
  });
}

function useAuthoringCreate(issue: string, saved: () => void) {
  const query = useQueryClient();
  const writes = useWrites();
  const target = `conversation-create:${issue}`;
  const recovered = useRef<number | undefined>(undefined);
  const [recovering, setRecovering] = useState(false);
  const [recoveryError, setRecoveryError] = useState<Error | null>(null);
  const request = (operation: Operation) =>
    writeRequest("post", "/api/v2/issues/{key}/node-operations", { key: issue }, { ops: [operation] });
  const finish = useCallback(async () => {
    await query.invalidateQueries({ queryKey: ["conversation-nodes", issue] });
    saved();
  }, [issue, query, saved]);
  const write = useKeyedWrite({
    issue,
    label: (operation: Operation) => `Create ${operation.kind ?? "conversation node"}`,
    onError: (error) =>
      error instanceof ApiError && error.code === "NODE_CHANGED"
        ? query.invalidateQueries({ queryKey: ["conversation-nodes", issue] })
        : undefined,
    request,
    target: () => target,
    onSuccess: (answer) => (answer === null ? undefined : finish()),
  });

  useEffect(
    () =>
      writes.onOutcome((outcome) => {
        if (outcome.write.id !== recovered.current) return;
        recovered.current = undefined;
        setRecovering(false);
        if (outcome.kind === "landed") void finish();
        if (outcome.kind === "refused") setRecoveryError(outcome.refusal);
      }),
    [finish, writes]
  );

  const submit = (operation: Operation) => {
    if (recovered.current !== undefined || write.isPending) return;
    setRecoveryError(null);
    const body = hashKey([request(operation).body]);
    const login = signedInLogin(query);
    const held =
      login === undefined
        ? undefined
        : writes.picked({ target }).find(
            (entry) =>
              entry.login === login &&
              (isLive(entry) ||
                (entry.status === "refused" && retriesUnderItsKey(entry.refusal))) &&
              hashKey([writes.requestOf(entry.id)?.body]) === body
          );
    if (held === undefined) {
      write.mutate(operation);
      return;
    }
    recovered.current = held.id;
    setRecovering(true);
    if (held.status === "refused") writes.retry(held.id);
  };
  return { submit, isPending: write.isPending || recovering, error: recoveryError ?? write.error };
}

function AuthoringForm({ draft, held }: { draft: Draft; held: Authoring }): ReactNode {
  const { setDraft } = held;
  const saved = useCallback(() => setDraft(null), [setDraft]);
  const write = useAuthoringCreate(held.issue, saved);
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
    write.submit(operation);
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
      {write.error === null ? null : <p role="alert">{write.error.message}</p>}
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
        <ConversationRow held={held} key={node.id} node={node} showSource={showSource} />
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
  const write = useAuthoringWrite(held.issue);
  const run = (
    name: string,
    send: (bounds: WriteBounds) => Promise<unknown>,
    saved?: () => void
  ) => {
    if (!write.isPending)
      write.mutate(
        { signature: name, send },
        saved === undefined ? undefined : { onSuccess: saved }
      );
  };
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
      ops.push({ op: "set", fields: { negative_control: edited.control }, ...target });
    }
    run(
      JSON.stringify(ops),
      (bounds) => api.writeConversationNodes(held.issue, { ops }, bounds),
      () => setEdited(null)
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
                required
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
                if (node.state === "proposed")
                  run(`accept:${revision}`, (bounds) =>
                    api.settleConversationNode(held.issue, reference, revision, bounds)
                  );
                else
                  run(`reopen:${revision}`, (bounds) =>
                    api.reopenConversationNode(held.issue, reference, revision, bounds)
                  );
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
                run(JSON.stringify(op), (bounds) =>
                  api.writeConversationNodes(held.issue, { ops: [op] }, bounds)
                );
              }}
              type="button"
            >
              Reject
            </button>
          )}
        </div>
      ) : null}
      {write.error === null ? null : <p role="alert">{write.error.message}</p>}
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

function SourceLink({ issue, node }: { issue: string; node: AuthoredNode }): ReactNode {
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
