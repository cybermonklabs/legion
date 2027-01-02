import { REQUEST_DEADLINE_MS } from "../../api/client";
import { refusedByClosing } from "./refused-by-closing";
import { NEW_POST_PAUSE_MS, type TreeLineStore } from "./tree-line-store";
import { holdsNoWords, isAtRest, type Line, unsaved } from "./tree-lines";

const NO_ANSWER_MS = REQUEST_DEADLINE_MS + 5_000;
const WRITTEN_MS = 500;

type LinesStore = Pick<TreeLineStore, "snapshot" | "subscribe" | "sync">;

export interface ClosedIssuePage {
  readonly isClosed: boolean;
  readonly isRead: boolean;
  readonly leave: (key: string) => void;
  readonly opened: { readonly at: number; readonly key: string | null };
}

async function inTurn(
  issueKey: string,
  signal: AbortSignal,
  take: () => Promise<void>
): Promise<void> {
  const { locks } = navigator;
  await (locks ? locks.request(`dispatch.tree-lines:${issueKey}`, { signal }, take) : take());
}

async function untilAnswered(store: LinesStore): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  let wasOut: boolean | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const look = () => {
    const isOut = store.snapshot().sending.size > 0;
    if (isOut === wasOut) return;
    wasOut = isOut;
    clearTimeout(timer);
    timer = setTimeout(resolve, isOut ? NO_ANSWER_MS : WRITTEN_MS);
  };
  const stop = store.subscribe(look);
  look();
  await promise;
  stop();
}

export function closedIssueTurns(
  issueKey: string,
  store: LinesStore,
  page: { readonly current: ClosedIssuePage }
): { readonly end: () => void; readonly look: () => void } {
  const left = new AbortController();
  const heldBack = new Set<string>();
  const letBy = new Set<string>();
  let sent: { readonly isClosed: boolean; readonly keys: Set<string> } | undefined;
  let isAsking = false;
  let pause: ReturnType<typeof setTimeout> | undefined;

  const sentNow = () => {
    const { isClosed } = page.current;
    if (sent?.isClosed !== isClosed) sent = { isClosed, keys: new Set() };
    return sent.keys;
  };

  const pauseLeft = ({ key, typedAt = 0 }: Line) => {
    const { opened } = page.current;
    const at = opened.key === key ? Math.max(typedAt, opened.at) : typedAt;
    return Math.min(NEW_POST_PAUSE_MS, at + NEW_POST_PAUSE_MS - Date.now());
  };

  const waiting = () => {
    const { isClosed, isRead } = page.current;
    const keys = sentNow();
    if (!isRead) return [];
    return store.snapshot().lines.filter((line) => {
      if (keys.has(line.key) || !unsaved(line) || holdsNoWords(line)) return false;
      return line.failed === undefined
        ? isClosed || heldBack.has(line.key)
        : !isClosed && refusedByClosing(line);
    });
  };

  const isLetBy = ({ create, edit }: Line) => {
    const key = (create ?? edit)?.key;
    if (key === undefined || letBy.has(key)) return false;
    letBy.add(key);
    return true;
  };

  const closeStored = () => {
    const { leave, opened } = page.current;
    const line = store.snapshot().lines.find(({ key }) => key === opened.key);
    if (line !== undefined && isAtRest(line) && pauseLeft(line) <= 0) leave(line.key);
  };

  const take = async () => {
    (globalThis as unknown as { __lt?: (name: string, data?: unknown) => void }).__lt?.("turn starts", { before: store.snapshot().lines });
    store.sync();
    (globalThis as unknown as { __lt?: (name: string, data?: unknown) => void }).__lt?.("turn synced", { lines: store.snapshot().lines, letBy: [...letBy] });
    closeStored();
    const { sending } = store.snapshot();
    const due = waiting().filter(
      (line) => pauseLeft(line) <= 0 && !sending.has(line.key) && !isLetBy(line)
    );
    for (const { key } of due) {
      sentNow().add(key);
      heldBack.delete(key);
      (globalThis as unknown as { __lt?: (name: string, data?: unknown) => void }).__lt?.("turn sends", { key });
      page.current.leave(key);
    }
    if (store.snapshot().sending.size > 0) await untilAnswered(store);
    (globalThis as unknown as { __lt?: (name: string, data?: unknown) => void }).__lt?.("turn ends", { due: due.map(({ key }) => key) });
  };

  const look = () => {
    clearTimeout(pause);
    if (left.signal.aborted) return;
    const lines = waiting();
    if (isAsking) return;
    const due = lines.filter((line) => pauseLeft(line) <= 0);
    if (due.length > 0) {
      for (const { key } of due) heldBack.add(key);
      isAsking = true;
      (globalThis as unknown as { __lt?: (name: string, data?: unknown) => void }).__lt?.("asks a turn", { due: due.map(({ key }) => key) });
      inTurn(issueKey, left.signal, take).then(
        () => {
          isAsking = false;
          look();
        },
        () => {
          isAsking = false;
        }
      );
    } else if (lines.length > 0) pause = setTimeout(look, Math.min(...lines.map(pauseLeft)));
  };

  return {
    end: () => {
      clearTimeout(pause);
      left.abort();
    },
    look,
  };
}
