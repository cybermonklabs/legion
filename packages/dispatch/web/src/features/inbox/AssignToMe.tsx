import { useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  type RefObject,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { inboxQuery } from "../../api/queries";
import { readOut } from "../../api/query-client";
import { useReadBound } from "../../api/read-bound";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import { heldPress, useHeldThroughAnswer } from "../../components/held-press";
import { QueryError } from "../../components/QueryError";
import {
  secondaryButtonBorder,
  secondaryButtonDisabledText,
  secondaryButtonHoverBorder,
  secondaryButtonText,
} from "../../theme/shell-classes";
import { type IssueAssigneeWrite, useIssueAssignee } from "../issue/useIssueAssignee";
import { useInboxWrites } from "./ask-writes";

const inboxKey = inboxQuery().queryKey;

type AssignShown = Readonly<Pick<IssueAssigneeWrite, "error" | "failed" | "pending">> & {
  readonly retryable: boolean;
};

const NOTHING_SAVED: AssignShown = {
  error: undefined,
  failed: false,
  pending: false,
  retryable: false,
};

const SAVING: AssignShown = {
  error: undefined,
  failed: false,
  pending: true,
  retryable: false,
};

export interface AskAssignWrite extends AssignShown {
  readonly retry: (() => void) | undefined;
  readonly submit: (viewer: string) => void;
}

export interface AskAssignWrites {
  readonly draw: (askId: string, issueKey: string) => () => void;
  readonly live: ReadonlySet<string>;
  readonly of: (askId: string) => AskAssignWrite;
  readonly out: ReadonlySet<string>;
  /** The press the reader made the newest save of `askId` under (`pressOfWrite`), its press's or
   *  its Retry's; null where none was made here. */
  readonly pressOf: (askId: string) => WritePress;
}

export const AskAssignWritesContext = createContext<AskAssignWrites | undefined>(undefined);

export function useAskAssign(askId: string): AskAssignWrite {
  return useInboxWrites(AskAssignWritesContext).of(askId);
}

interface AssignEntry {
  readonly issueKey: string;
  readonly shown: AssignShown;
}

export function AskAssignWritesProvider({ children }: { children: ReactNode }): ReactNode {
  const [entries, setEntries] = useState<ReadonlyMap<string, AssignEntry>>(() => new Map());
  const [drawn] = useState(() => new Map<string, number>());
  const [made] = useState(() => new Map<string, RefObject<IssueAssigneeWrite>>());
  /** The press each ask's newest save was made under (`pressOfWrite`), its press's or its
   *  Retry's, which the save's hold through the Inbox's read after it lands keeps live
   *  (`AssignWrite`). */
  const [pressed] = useState(() => new Map<string, WritePress>());
  const update = useCallback(
    (askId: string, change: (entry: AssignEntry) => AssignEntry) => {
      const controlDrawn = drawn.has(askId);
      setEntries((current) => {
        const entry = current.get(askId);
        if (entry === undefined) return current;
        const next = change(entry);
        const kept = controlDrawn || next.shown.pending || next.shown.failed;
        if (kept && next === entry) return current;
        const changed = new Map(current);
        if (kept) changed.set(askId, next);
        else changed.delete(askId);
        return changed;
      });
    },
    [drawn]
  );
  const draw = useCallback(
    (askId: string, issueKey: string) => {
      const controls = drawn.get(askId) ?? 0;
      drawn.set(askId, controls + 1);
      if (controls === 0) {
        setEntries((current) =>
          current.has(askId)
            ? current
            : new Map(current).set(askId, { issueKey, shown: NOTHING_SAVED })
        );
      }
      return () => {
        const left = (drawn.get(askId) ?? 0) - 1;
        if (left > 0) {
          drawn.set(askId, left);
          return;
        }
        drawn.delete(askId);
        update(askId, (entry) => entry);
      };
    },
    [drawn, update]
  );
  const report = useCallback(
    (askId: string, shown: AssignShown) =>
      update(askId, (entry) =>
        entry.shown.error === shown.error &&
        entry.shown.failed === shown.failed &&
        entry.shown.pending === shown.pending &&
        entry.shown.retryable === shown.retryable
          ? entry
          : { ...entry, shown }
      ),
    [update]
  );
  const writes = useMemo<AskAssignWrites>(() => {
    const out = new Set<string>();
    const live = new Set<string>();
    for (const [askId, { shown }] of entries) {
      if (shown.pending) out.add(askId);
      if (shown.pending || shown.failed) live.add(askId);
    }
    const writeOf = (askId: string): IssueAssigneeWrite => {
      const write = made.get(askId)?.current;
      if (write === undefined) {
        throw new Error(`Assign to me of ${askId} was pressed before the Inbox drew its write`);
      }
      return write;
    };
    return {
      draw,
      live,
      of: (askId) => {
        const shown = entries.get(askId)?.shown ?? NOTHING_SAVED;
        return {
          ...shown,
          retry: shown.retryable
            ? () => {
                const retry = writeOf(askId).retry;
                if (retry === undefined) return;
                pressed.set(askId, pressOfWrite());
                retry();
                update(askId, (entry) => ({ ...entry, shown: SAVING }));
              }
            : undefined,
          submit: (viewer) => {
            pressed.set(askId, pressOfWrite());
            writeOf(askId).submit(viewer);
            update(askId, (entry) => ({ ...entry, shown: SAVING }));
          },
        };
      },
      out,
      pressOf: (askId) => pressed.get(askId) ?? null,
    };
  }, [draw, entries, made, pressed, update]);
  return (
    <>
      {[...entries].map(([askId, { issueKey }]) => (
        <AssignWrite
          askId={askId}
          issueKey={issueKey}
          key={askId}
          made={made}
          pressed={pressed}
          report={report}
        />
      ))}
      <AskAssignWritesContext value={writes}>{children}</AskAssignWritesContext>
    </>
  );
}

function AssignWrite({
  askId,
  issueKey,
  made,
  pressed,
  report,
}: {
  askId: string;
  issueKey: string;
  made: Map<string, RefObject<IssueAssigneeWrite>>;
  pressed: Map<string, WritePress>;
  report: (askId: string, shown: AssignShown) => void;
}): ReactNode {
  const write = useIssueAssignee(issueKey, null);
  const latest = useRef(write);
  useLayoutEffect(() => {
    latest.current = write;
  });
  useLayoutEffect(() => {
    made.set(askId, latest);
    return () => {
      made.delete(askId);
    };
  }, [askId, made]);
  const client = useQueryClient();
  const [, holdThrough] = useReadBound(inboxKey);
  // The write store starts the Inbox read without awaiting it. Keep the save out until that read
  // can report who the question now waits on, with its press's hand-off live. The landing is
  // noted while rendering, so no commit reports the save done before that read.
  const [landing, setLanding] = useState({ pending: write.pending, reading: false });
  if (landing.pending !== write.pending) {
    setLanding({ pending: write.pending, reading: landing.pending && !write.failed });
  }
  const { reading } = landing;
  useLayoutEffect(() => {
    if (!reading) return;
    const done = () => setLanding((current) => ({ ...current, reading: false }));
    const read = readOut(client, inboxKey);
    if (read === undefined) {
      done();
      return;
    }
    void holdThrough(read, pressed.get(askId) ?? null).then(done);
  }, [askId, client, holdThrough, pressed, reading]);
  const { error, failed } = write;
  const pending = write.pending || reading;
  const retryable = write.retry !== undefined;
  useLayoutEffect(() => {
    report(askId, { error, failed, pending, retryable });
  }, [askId, error, failed, pending, report, retryable]);
  return null;
}

export function AssignToMe({
  askId,
  issueKey,
  viewer,
}: {
  askId: string;
  issueKey: string;
  viewer: string;
}): ReactNode {
  const writes = useInboxWrites(AskAssignWritesContext);
  const { draw } = writes;
  useLayoutEffect(() => draw(askId, issueKey), [askId, draw, issueKey]);
  const write = writes.of(askId);
  const held = useHeldThroughAnswer(write.pending);
  return (
    <>
      <button
        aria-label={write.pending ? `Assigning ${issueKey} to you…` : `Assign ${issueKey} to me`}
        className={`min-h-11 shrink-0 rounded-lg px-2 py-1 text-xs font-medium md:min-h-8 ${secondaryButtonBorder} ${secondaryButtonText} ${secondaryButtonHoverBorder} ${secondaryButtonDisabledText}`}
        data-inbox-assign=""
        {...heldPress(held, () => write.submit(viewer))}
        type="button"
      >
        {write.pending ? "Assigning…" : "Assign to me"}
      </button>
      {write.failed ? (
        <div className="basis-full">
          <QueryError
            message={write.error ?? `Could not assign ${issueKey} to you.`}
            onRetry={write.retry}
            retrying={write.pending}
          />
        </div>
      ) : null}
    </>
  );
}
