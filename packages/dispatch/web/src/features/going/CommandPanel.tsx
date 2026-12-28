import { Button } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { api, ApiError, apiErrorMessage, isNotOfferedYet, writeRequest } from "../../api/client";
import { readEventStream } from "../../api/event-stream";
import type { Body, Result } from "../../api/paths";
import type { GoingBlockData } from "../../api/types";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { borderDefault, card, inputClasses, textMutedOnSurface } from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { routeProjectOf } from "../refs/page-routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { issueOfPage } from "../search/bar-scope";
import { AnswerBlock } from "../search/blocks/AnswerBlock";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { ReviewChoice, type ReviewMode } from "./ReviewMode";

const runs = "/api/v2/going-runs";
const runPath = "/api/v2/going-runs/{id}";
const reviewPath = "/api/v2/going-runs/{id}/plan-review";
const revisions = "/api/v2/going-runs/{id}/plan-revisions";
const reversal = "/api/v2/going-runs/{id}/reversal";
type Run = Result<typeof runPath, "get">;
type Plan = NonNullable<Run["plan"]>;
type Review = Body<typeof reviewPath, "put">;
type Revision = Body<typeof revisions, "post">;
type Receipt = Result<typeof reversal, "put">;
export type CommandInput = Body<typeof runs, "post"> & { line: "ask" | "do" };

function valueText(value: unknown) {
  if (value == null) return "None";
  return typeof value === "string" ? value : JSON.stringify(value, null, 2);
}

function accessRefused(error: unknown) {
  return error instanceof ApiError && [401, 403, 404].includes(error.status) && !isNotOfferedYet(error);
}

export function PlanReview({ plan, refresh }: { plan: Plan; refresh: (error?: unknown) => void }) {
  const rows = plan.rows ?? [];
  const [omitted, setOmitted] = useState(new Set<number>());
  const [edits, setEdits] = useState<Record<number, Record<string, string>>>({});
  const [draft, setDraft] = useState<{ row: number; replacement: string }>();
  const [notice, setNotice] = useState("");
  const selected = new Set<number>();
  for (const row of rows) {
    if (row.state === "waiting" && !omitted.has(row.row) &&
        (row.needs ?? []).every((i) => selected.has(i) || rows[i]?.state === "done")) {
      selected.add(row.row);
    }
  }
  const review = useKeyedWrite<Plan, Review>({
    inline: true,
    label: (input) => input.decision === "approve" ? "Approve selected changes" : "Reject changes",
    request: (input) => writeRequest("put", reviewPath, { id: plan.run }, input),
    target: () => plan.run,
    onSuccess: (next) => {
      if (next?.state === "waiting") setNotice("An item changed. Review the current values again.");
      refresh();
    },
    onError: (error) => {
      setNotice(apiErrorMessage(error, "The review did not reach Dispatch."));
      refresh(error);
    },
  });
  const revise = useKeyedWrite<Plan, Revision>({
    inline: true,
    label: () => "Save revised draft",
    request: (input) => writeRequest("post", revisions, { id: plan.run }, input),
    target: () => plan.run,
    onSuccess: () => refresh(),
    onError: (error) => {
      setNotice(apiErrorMessage(error, "The draft revision did not reach Dispatch."));
      refresh(error);
    },
  });
  const waiting = plan.state === "waiting";
  const version = { plan: plan.plan, version: plan.version };
  return (
    <form
      aria-label="Review changes"
      className="space-y-3"
      onSubmit={(event) => {
        event.preventDefault();
        if (!waiting || draft || review.isPending || selected.size === 0) return;
        review.mutate({
          ...version,
          decision: "approve",
          rows: rows.filter((row) => row.state === "waiting").map(({ row }) => ({
            row, tick: selected.has(row), ...(selected.has(row) && edits[row] ? { values: edits[row] } : {}),
          })),
        });
      }}
    >
      <p>{plan.summary}</p>
      {rows.map((row) => {
        const args = row.arguments as Record<string, unknown> | null;
        const editable = (row.fields ?? (row.class === "create_plain" ? ["title"] : []))
          .filter((name) => typeof args?.[name] === "string" && row.class !== "document");
        const replacement = row.tool === "dispatch_suggest" && typeof args?.replace_with === "string"
          ? args.replace_with : undefined;
        const after = row.after as { diff?: string; summary?: string; target?: string; delivery?: string; body?: string } | null;
        return (
          <fieldset className={`space-y-2 rounded border p-3 ${borderDefault}`} key={row.row}>
            <label className="flex items-center gap-2 font-medium">
              {waiting && row.state === "waiting" ? (
                <input
                  checked={selected.has(row.row)}
                  disabled={!!draft || review.isPending || (row.needs ?? []).some((i) => !selected.has(i) && rows[i]?.state !== "done")}
                  onChange={(event) => {
                    const next = new Set(omitted);
                    if (event.target.checked) next.delete(row.row);
                    else next.add(row.row);
                    setOmitted(next);
                  }}
                  type="checkbox"
                />
              ) : <span>{row.state}</span>}
              {row.issue || row.item} · {row.class === "message" ? "Message" : row.fields?.join(", ") || row.class.replaceAll("_", " ")}
            </label>
            {row.class === "message" ? (
              <div className="space-y-1">
                <p>To {after?.target} · {after?.delivery}</p>
                <p className="whitespace-pre-wrap">{after?.body}</p>
                <p className={textMutedOnSurface}>Undo cannot recall a sent message.</p>
              </div>
            ) : typeof after?.diff === "string" ? (
              <>
                {after.summary && after.summary !== plan.summary && <p>{after.summary}</p>}
                <details><summary>Show changes</summary><pre className="whitespace-pre-wrap">{after.diff}</pre></details>
                {waiting && row.state === "waiting" && replacement !== undefined && (
                  draft?.row === row.row ? (
                    <div className="space-y-2">
                      <label className="block">
                        Proposed replacement
                        <textarea
                          className={`block w-full rounded border p-2 ${inputClasses(false)}`}
                          disabled={revise.isPending || revise.isSuccess}
                          onChange={(event) => setDraft({ row: row.row, replacement: event.target.value })}
                          rows={6}
                          value={draft.replacement}
                        />
                      </label>
                      <div className="flex flex-wrap gap-2">
                        <Button
                          refused={revise.isSuccess ? "Loading the revised draft." : draft.replacement === replacement ? "Change the proposed wording first." : undefined}
                          onClick={() => revise.mutate({ ...version, row: row.row, replace_with: draft.replacement })}
                          pending={revise.isPending}
                          type="button"
                          variant="secondary-compact"
                        >Save revised draft</Button>
                        <Button pending={revise.isPending} refused={revise.isSuccess ? "Loading the revised draft." : undefined} onClick={() => setDraft(undefined)} type="button" variant="secondary-compact">Cancel</Button>
                      </div>
                    </div>
                  ) : (
                    <Button
                      refused={draft ? "Finish the open revision first." : undefined}
                      pending={review.isPending}
                      onClick={() => { setNotice(""); setDraft({ row: row.row, replacement }); }}
                      type="button"
                      variant="secondary-compact"
                    >Revise draft</Button>
                  )
                )}
              </>
            ) : (
              <div className="grid grid-cols-2 gap-3 break-words text-xs">
                <div><strong>Before</strong><pre className="whitespace-pre-wrap">{valueText(row.before)}</pre></div>
                <div><strong>After</strong><pre className="whitespace-pre-wrap">{valueText(row.after)}</pre></div>
              </div>
            )}
            {waiting && selected.has(row.row) && editable.map((name) => (
              <label className="block" key={name}>
                Edit {name}
                <input
                  className={inputClasses(false)}
                  disabled={!!draft || review.isPending}
                  onChange={(event) => setEdits({ ...edits, [row.row]: { ...edits[row.row], [name]: event.target.value } })}
                  value={edits[row.row]?.[name] ?? String(args?.[name])}
                />
              </label>
            ))}
          </fieldset>
        );
      })}
      {notice && <p role="alert">{notice}</p>}
      {waiting && (
        <div className="flex gap-2">
          <Button pending={review.isPending} refused={draft ? "Finish the open revision first." : selected.size ? undefined : "Select a change first."} type="submit" variant="secondary-compact">Approve selected</Button>
          <Button pending={review.isPending} refused={draft ? "Finish the open revision first." : undefined} onClick={() => review.mutate({ ...version, decision: "reject" })} type="button" variant="secondary-compact">Reject</Button>
        </div>
      )}
    </form>
  );
}

function Turn({ id, login, send }: { id: string; login: string; send: (input: CommandInput) => void }) {
  const location = useLocation();
  const client = useQueryClient();
  const [words, setWords] = useState("");
  const [text, setText] = useState("");
  const [block, setBlock] = useState<GoingBlockData>();
  const [receipt, setReceipt] = useState<Receipt>();
  const [streamError, setStreamError] = useState(false);
  const [level, setLevel] = useState("standard");
  const [mode, choose] = useState<ReviewMode>("ask");
  const key = ["going-run", login, id];
  const run = useQuery({
    queryKey: key,
    queryFn: ({ signal }) => api.get(runPath, { id }, undefined, { signal }),
    retry: false,
    gcTime: 0,
  });
  const withdraw = useCallback((reloadTurn: boolean) => {
    setText("");
    setBlock(undefined);
    setReceipt(undefined);
    void client.resetQueries({ queryKey: ["going-history", login], exact: true });
    if (reloadTurn) void client.resetQueries({ queryKey: ["going-run", login, id], exact: true });
  }, [client, id, login]);
  useEffect(() => {
    if (accessRefused(run.error)) withdraw(false);
  }, [run.error, withdraw]);
  const refresh = (error?: unknown) => {
    if (accessRefused(error)) {
      withdraw(true);
      return;
    }
    void client.invalidateQueries({ queryKey: key, exact: true });
  };
  const undo = useKeyedWrite<Receipt>({
    label: () => "Undo this run",
    request: () => writeRequest("put", reversal, { id }),
    target: () => id,
    onSuccess: (result) => { if (result) setReceipt(result); refresh(); },
    onError: refresh,
  });
  const stop = useKeyedWrite<Run | undefined>({
    label: () => "Stop the command",
    request: () => writeRequest("put", "/api/v2/going-runs/{id}/state", { id }, { state: "stopped" }),
    target: () => id,
    onSuccess: (result) => result === undefined ? withdraw(true) : refresh(),
    onError: refresh,
  });
  const state = run.data?.state;
  const active = state === "working" || state === "queued";
  useEffect(() => {
    if (!state || state === "waiting") return;
    const controller = new AbortController();
    const { signal } = controller;
    setStreamError(false);
    const withdrawStream = () => {
      controller.abort();
      withdraw(true);
    };
    const read = async () => {
      let last: string | undefined;
      let answer = "";
      const changed = () => client.invalidateQueries({ queryKey: ["going-run", login, id], exact: true });
      while (!signal.aborted) {
        const result = await readEventStream(`${runs}/${encodeURIComponent(id)}/events`, (event) => {
          if (event.name === "end" && (event.id === undefined || event.id === last)) {
            const end = JSON.parse(event.data) as { reason?: string };
            if (end.reason === "CALL_REFUSED") return withdrawStream();
          }
          last = event.id ?? last;
          if (event.name === "reply" || event.name === "text") {
            const frame = JSON.parse(event.data) as { text: string };
            answer = event.name === "reply" ? frame.text : answer + frame.text;
            setText(answer);
          } else if (event.name === "block") setBlock(JSON.parse(event.data) as GoingBlockData);
          else if (event.name === "plan" || event.name === "end") void changed();
        }, signal, last, (error) => {
          if (accessRefused(error)) withdrawStream();
        });
        if (signal.aborted || result === "end") return;
        await changed();
        const current = client.getQueryData<Run>(["going-run", login, id]);
        if (current?.state !== "working" && current?.state !== "queued") return;
        if (last === undefined) throw new Error("Dispatch disconnected before sending a response.");
      }
    };
    void read().catch(() => { if (!signal.aborted) setStreamError(true); });
    return () => controller.abort();
  }, [client, id, login, state, withdraw]);
  if (run.isError) return <p role="alert">{apiErrorMessage(run.error, "This run is unavailable.")}</p>;
  if (!run.data) return <p role="status">Opening…</p>;
  const { plan, undoable, stop_reason } = run.data;
  const follow = (line: CommandInput["line"]) => {
    if (words.trim() === "") return;
    const { pathname, search } = location;
    send({ words, line, level, mode: line === "do" ? mode : "ask", continues: id, context: {
      path: pathname, issue: issueOfPage(pathname, search) ?? "", project: routeProjectOf(pathname) ?? "",
    } });
  };
  return (
    <div className="space-y-4">
      <h2 className="font-medium">{run.data.words}</h2>
      {active && <p role="status">Working…</p>}
      {stop_reason && <p role="status">{stop_reason}</p>}
      {streamError && <p role="alert">Dispatch disconnected. Reopen this run to read the answer.</p>}
      {text && <MarkdownBody chips markdown={text} softBreaks="line" surface="agent-turn-text" taskComments={WHOLE_TEXT} />}
      {block && <AnswerBlock block={block} whole />}
      {plan && <PlanReview key={plan.version} plan={plan} refresh={refresh} />}
      {undoable && !receipt && <Button pending={undo.isPending} onClick={() => undo.mutate()} type="button" variant="secondary-compact">Undo</Button>}
      {receipt?.lines?.map((line) => (
        <p key={`${line.plan}/${line.row}`}>
          {line.fields?.map((item) => {
            const result = item.message || (item.ok ? "undone" : "kept");
            return `${item.field}: ${result}${item.by?.id ? ` (${item.by.id})` : ""}`;
          }).join(" · ")}
        </p>
      ))}
      {active && <Button pending={stop.isPending} onClick={() => stop.mutate()} type="button" variant="secondary-compact">Stop</Button>}
      {run.data.finished_at && (
        <form className="space-y-2" onSubmit={(event) => { event.preventDefault(); follow("ask"); }}>
          <input aria-label="Follow up" className={inputClasses(false)} onChange={(event) => setWords(event.target.value)} placeholder="Follow up" value={words} />
          <ReviewChoice choose={choose} value={mode} />
          <div className="flex flex-wrap gap-2">
            <select aria-label="Work level" onChange={(event) => setLevel(event.target.value)} value={level}>
              <option value="fast">Fast</option><option value="standard">Standard</option><option value="deep">Deep</option>
            </select>
            <Button type="submit" variant="secondary-compact">Ask</Button>
            <Button onClick={() => follow("do")} type="button" variant="secondary-compact">Propose changes</Button>
          </div>
        </form>
      )}
    </div>
  );
}

export default function CommandPanel({ input, login }: { input?: CommandInput; login: string }) {
  const [open, setOpen] = useState(true);
  const [wide, setWide] = useState(false);
  const client = useQueryClient();
  const historyKey = ["going-history", login];
  const pageCount = useRef(1);
  const history = useQuery({
    enabled: open,
    queryKey: historyKey,
    queryFn: async ({ signal }) => {
      const wanted = pageCount.current;
      for (let attempt = 0; ; attempt++) {
        const first = await api.getCommandHistory(0, signal);
        const pages = [first];
        const cached = client.getQueryData<{ pages: typeof pages }>(historyKey);
        if (cached && cached.pages[0]?.revision !== first.revision && !signal.aborted) {
          client.setQueryData(historyKey, { pages: [], hasMore: true });
        }
        let page = first;
        for (let read = 1; ; read++) {
          const count = page.items?.length ?? 0;
          const offset = page.offset + count;
          const hasMore = count > 0 && offset < page.total;
          if (!hasMore || read >= wanted || attempt === 2) return { pages, hasMore, read };
          page = await api.getCommandHistory(offset, signal);
          if (page.revision !== first.revision) {
            if (!signal.aborted) client.setQueryData(historyKey, { pages: [], hasMore: true });
            break;
          }
          if (!page.revision) pages.length = 0;
          pages.push(page);
        }
      }
    },
    gcTime: 0,
    retry: false,
  });
  const historyDenied = accessRefused(history.error);
  useEffect(() => {
    if (historyDenied && history.data) {
      void client.resetQueries({ queryKey: ["going-history", login], exact: true });
    }
  }, [client, historyDenied, history.data, login]);
  const [id, select] = useState<string>();
  const submitted = useRef<CommandInput | undefined>(undefined);
  const start = useKeyedWrite<Result<typeof runs, "post">, CommandInput>({
    label: (request) => request.line === "ask" ? "Ask Dispatch" : "Propose changes",
    request: (request) => writeRequest("post", runs, {}, request),
    target: () => undefined,
    onSuccess: (run) => {
      if (!run) return;
      void client.invalidateQueries({ queryKey: historyKey });
      select(run.id);
    },
  });
  const send = start.mutate;
  useEffect(() => {
    if (submitted.current === input) return;
    submitted.current = input;
    setOpen(true);
    if (input) send(input);
  }, [input, send]);
  if (!open) {
    return <div className="fixed right-4 bottom-4 z-30"><Button onClick={() => setOpen(true)} type="button" variant="secondary-compact">Open conversation</Button></div>;
  }
  return (
    <aside
      aria-label="Command conversation"
      className={`fixed inset-y-0 right-0 z-30 w-full overflow-auto border-l p-4 text-sm shadow-lg ${wide ? "" : "sm:max-w-md"} ${borderDefault} ${card}`}
      onKeyDown={(event) => {
        if (inputMethodKey(event)) return;
        if (event.key === "Escape") setOpen(false);
        if (event.key.toLowerCase() === "k" && event.shiftKey && (event.ctrlKey || event.metaKey)) {
          event.preventDefault();
          setWide(false);
        }
      }}
    >
      <header className={`mb-4 flex items-center gap-2 ${textMutedOnSurface}`}>
        <select aria-label="History" className="min-w-0 flex-1" onChange={(event) => select(event.target.value)} value={id ?? ""}>
          <option value="">History</option>
          {!historyDenied && history.data?.pages.flatMap((page) => (page.items ?? []).map((entry) => (
            <option key={entry.id} value={entry.id}>
              {entry.state === "waiting" ? "Review: " : ""}{entry.words}
            </option>
          )))}
        </select>
        {!historyDenied && history.data?.hasMore && (
          <Button pending={history.isFetching} onClick={() => {
            pageCount.current = (history.data?.read ?? 0) + 1;
            void history.refetch();
          }} type="button" variant="secondary-compact">
            Older
          </Button>
        )}
        <Button onClick={() => setWide(!wide)} type="button" variant="secondary-compact">{wide ? "To side" : "Widen"}</Button>
        <Button onClick={() => setOpen(false)} type="button" variant="secondary-compact">Close</Button>
      </header>
      {history.isError && <p role="alert">Dispatch could not load your history.</p>}
      {start.isPending && <p role="status">Starting…</p>}
      {start.isError && <p role="alert">{apiErrorMessage(start.error, "Dispatch could not start this run.")}</p>}
      {id && !start.isPending && <Turn id={id} key={id} login={login} send={send} />}
    </aside>
  );
}
