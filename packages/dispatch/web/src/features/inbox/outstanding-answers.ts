import type { InboxRow } from "@legion/contracts";
import { type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import {
  type Context,
  createContext,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import {
  api,
  isSpecFormRefusal,
  type WriteBounds,
  type WriteMethod,
  type WriteRequest,
} from "../../api/client";
import { useKeyedMutationState } from "../../api/pending-writes";
import { inboxAsksKeys, inboxKey, myAsksKey, myInboxKey } from "../../api/queries";
import { askWritten } from "../../api/write-events";
import { pressOfWrite, type WritePress } from "../../components/focus-place";
import type { ReviewScope } from "../doc/review-write";
import { endedWithoutVerdict } from "../writes/keyed-write";
import {
  type KeyedPress,
  type KeyedWriteOptions,
  type SubjectWriteOptions,
  type SubjectWrites,
  useDrawn,
  useKeyedWrite,
} from "../writes/useKeyedWrite";
import { plainWrite, type WriteKind } from "../writes/write-store";
import {
  type AskPress,
  type AskRetryRefusals,
  NO_INBOX,
  pressAsk,
  useAskWrites,
  useInboxSubject,
} from "./ask-writes";
import { requestApprovalWrite } from "./request-approval-write";

const OUTSTANDING_ANSWER_KEY = ["outstanding-answer"];

type InboxRowsBefore =
  | { readonly lists: readonly [QueryKey, InboxRow[] | undefined][]; landedAt?: number }
  | undefined;

interface AnswerAttempt {
  readonly before: InboxRowsBefore;
  readonly focus: WritePress;
}

export interface OutstandingAnswerWriteOptions<TData, TVariables extends AskPress> {
  readonly drawnFor?: string;
  readonly scope?: string;
  readonly covers?: (variables: TVariables) => ReviewScope;
  readonly label: (variables: TVariables) => string;
  readonly made?: string;
  readonly request: (variables: TVariables) => WriteRequest<TData>;
  readonly write?: (variables: TVariables, bounds: WriteBounds) => Promise<TData>;
  readonly subject?: (variables: TVariables) => string;
  readonly about?: (variables: TVariables) => string | undefined;
  readonly versions?: string;
  readonly keepsRefusal?: boolean;
  readonly replacesRefused?: (refused: unknown) => boolean;
  readonly removesRow?: (variables: TVariables) => boolean;
  readonly takesRow?: (variables: TVariables) => boolean;
  readonly onPress?: (variables: TVariables) => void;
  readonly refreshesUnanswered?: (variables: TVariables) => boolean;
  readonly onError?: (
    error: Error,
    variables: TVariables,
    before: InboxRowsBefore,
    focus: WritePress
  ) => void;
  readonly onKeptRefusal?: (refusal: Error, id: number) => void;
  readonly onKeptSuccess?: SubjectWriteOptions<TData>["onKeptSuccess"];
  readonly onSettled?: () => void;
  readonly onSuccess?: (data: TData | null, variables: TVariables, focus: WritePress) => void;
}

export interface OutstandingAnswerWrite<TVariables> extends SubjectWrites {
  readonly error: Error | null;
  readonly isError: boolean;
  readonly isPending: boolean;
  readonly isSuccess: boolean;
  readonly method: WriteMethod | undefined;
  readonly mutate: (variables: TVariables) => void;
  readonly reset: () => void;
  readonly retry: () => void;
  readonly submittedAt: number;
  readonly variables: TVariables | undefined;
}

function outstandingAnswerWrite<TData, TVariables extends AskPress>(
  queryClient: QueryClient,
  surfaceOf: (press: TVariables) => OutstandingAnswerWriteOptions<TData, TVariables>,
  drawn: (press: TVariables) => boolean
): KeyedWriteOptions<TData, TVariables, AnswerAttempt, ReviewScope | null> {
  const removes = (press: TVariables) => surfaceOf(press).removesRow?.(press) ?? true;
  return {
    about: (press) => surfaceOf(press).about?.(press),
    detail: (press) => surfaceOf(press).covers?.(press) ?? null,
    holds: (press) => ({
      endsOn: askWritten(press.ask.id, ["ask.answered", "ask.resolved"]),
      keys: removes(press) ? inboxAsksKeys(queryClient) : [],
    }),
    inline: (press, refusal) =>
      surfaceOf(press).keepsRefusal !== true && (!isSpecFormRefusal(refusal) || drawn(press)),
    kind: (press) =>
      (surfaceOf(press).covers === undefined
        ? plainWrite
        : requestApprovalWrite) as WriteKind<ReviewScope | null>,
    mutationKey: OUTSTANDING_ANSWER_KEY,
    label: (press) => surfaceOf(press).label(press),
    made: (press) => surfaceOf(press).made,
    refreshesUnanswered: (press) => surfaceOf(press).refreshesUnanswered?.(press) ?? false,
    replacesRefused: (press, refused) => surfaceOf(press).replacesRefused?.(refused) === true,
    request: (press) => surfaceOf(press).request(press),
    subject: (press) => surfaceOf(press).subject?.(press),
    target: () => undefined,
    write: (press, bounds) => {
      const surface = surfaceOf(press);
      return surface.write === undefined
        ? api.send(surface.request(press), bounds)
        : surface.write(press, bounds);
    },
    onMutate: async (press) => {
      const focus = pressOfWrite();
      surfaceOf(press).onPress?.(press);
      if (!removes(press)) return { before: undefined, focus };
      await queryClient.cancelQueries({ queryKey: inboxKey });
      const lists = queryClient.getQueriesData<InboxRow[]>({ queryKey: inboxKey });
      queryClient.setQueriesData<InboxRow[]>({ queryKey: inboxKey }, (current) =>
        current?.filter((row) => row.id !== press.ask.id)
      );
      return { before: { lists }, focus };
    },
    onError: (error, press, attempt) => {
      const before = attempt?.before;
      if (before !== undefined) {
        for (const [key, rows] of before.lists) queryClient.setQueryData(key, rows);
        void queryClient.invalidateQueries({ queryKey: inboxKey });
      }
      surfaceOf(press).onError?.(error, press, before, attempt?.focus ?? null);
    },
    onSettled: (_data, _error, press) => {
      void queryClient.invalidateQueries({ queryKey: myAsksKey });
      void queryClient.invalidateQueries({ queryKey: myInboxKey });
      surfaceOf(press).onSettled?.();
    },
    onSuccess: (data, press, attempt) => {
      if (attempt.before !== undefined) attempt.before.landedAt = Date.now();
      surfaceOf(press).onSuccess?.(data, press, attempt.focus);
    },
  };
}

export type PressSurface = RefObject<OutstandingAnswerWriteOptions<unknown, AskPress>>;

export type OutstandingAnswerShown = Omit<
  OutstandingAnswerWrite<AskPress>,
  "mutate" | "reset" | "retry" | keyof SubjectWrites
> & {
  readonly about: string | undefined;
  readonly scope: string | undefined;
  readonly order: number | undefined;
};

export interface OutstandingAnswerWrites {
  readonly draw: (askId: string, surface: PressSurface) => () => void;
  readonly forget: (askId: string) => void;
  readonly of: (askId: string) => OutstandingAnswerShown;
  readonly out: ReadonlySet<string>;
  readonly owns: (key: string) => boolean;
  readonly retries: AskRetryRefusals;
  readonly pressedBy: (askId: string, surface: PressSurface) => boolean;
  readonly pressOf: (askId: string) => WritePress;
  readonly press: (press: AskPress, surface: PressSurface) => void;
  readonly retry: (askId: string, surface: PressSurface) => void;
}

export function useOutstandingAnswerWrites(): OutstandingAnswerWrites {
  const queryClient = useQueryClient();
  const [made] = useState(() => new WeakMap<AskPress, PressSurface>());
  const [drawn] = useState(() => new Map<string, Set<PressSurface>>());
  const surfaceOf = (press: AskPress): OutstandingAnswerWriteOptions<unknown, AskPress> => {
    const maker = made.get(press);
    if (maker === undefined) {
      throw new Error("An ask write was pressed with no surface to write it");
    }
    const options = maker.current;
    const shown = drawn.get(press.ask.id);
    if (shown?.has(maker)) return options;
    if (shown !== undefined) {
      for (const surface of shown) {
        if (surface.current.scope === options.scope) return surface.current;
      }
    }
    return options;
  };
  const writes = useAskWrites(
    pressAsk,
    outstandingAnswerWrite(queryClient, surfaceOf, (press) => {
      const { about, versions } = surfaceOf(press);
      return drawn.has(press.ask.id) && about?.(press) === versions;
    }),
    (askId) => drawn.has(askId)
  );
  const { forgetLanded } = writes;
  const draw = useCallback(
    (askId: string, surface: PressSurface) => {
      drawn.set(askId, (drawn.get(askId) ?? new Set()).add(surface));
      return () => {
        const surfaces = drawn.get(askId);
        surfaces?.delete(surface);
        if (surfaces?.size !== 0) return;
        drawn.delete(askId);
        forgetLanded(askId);
      };
    },
    [drawn, forgetLanded]
  );
  return useMemo(
    () => ({
      draw,
      forget: writes.forget,
      of: (askId: string): OutstandingAnswerShown => {
        const entry = writes.newest.get(askId);
        const failure = entry?.state === "failed" ? entry.failure : undefined;
        const maker = entry === undefined ? undefined : made.get(entry.press)?.current;
        return {
          about: entry === undefined ? undefined : maker?.about?.(entry.press),
          error: failure ?? null,
          isError: failure !== undefined,
          isPending: entry?.state === "out",
          isSuccess: entry?.state === "landed",
          method:
            endedWithoutVerdict(failure) && entry !== undefined
              ? maker?.request(entry.press).method
              : undefined,
          scope: maker?.scope,
          order: entry?.order,
          submittedAt: entry?.at ?? 0,
          variables: entry?.press,
        };
      },
      out: writes.out,
      owns: writes.owns,
      pressedBy: (askId: string, surface: PressSurface) => {
        const entry = writes.newest.get(askId);
        return entry !== undefined && made.get(entry.press) === surface;
      },
      pressOf: (askId: string) => {
        const entry = writes.newest.get(askId);
        if (entry === undefined) return null;
        return made.get(entry.press)?.current.takesRow?.(entry.press) === false
          ? null
          : entry.madeUnder;
      },
      press: (press: AskPress, surface: PressSurface) => {
        made.set(press, surface);
        writes.press(press);
      },
      retries: writes.retries,
      retry: (askId: string, surface: PressSurface) => {
        const entry = writes.newest.get(askId);
        if (
          entry?.state === "failed" &&
          made.get(entry.press)?.current.scope === surface.current.scope
        ) {
          made.set(entry.press, surface);
        }
        writes.retry(askId);
      },
    }),
    [draw, made, writes]
  );
}

export type AskTakenOut = (askId: string, listedAt: number) => boolean;

interface TakenOutPress {
  readonly askId: string;
  readonly landedAt: number | undefined;
}

export function useAsksTakenOut(): AskTakenOut {
  const presses = useKeyedMutationState({
    filters: {
      exact: true,
      mutationKey: OUTSTANDING_ANSWER_KEY,
      predicate: ({ state }) => state.status === "pending" || state.status === "success",
    },
    select: ({ state }): TakenOutPress | undefined => {
      const before = (state.context as AnswerAttempt | undefined)?.before;
      const press = state.variables as KeyedPress<AskPress> | undefined;
      if (before === undefined || press === undefined) return undefined;
      return {
        askId: press.variables.ask.id,
        landedAt: state.status === "success" ? (before.landedAt ?? 0) : undefined,
      };
    },
  });
  return useMemo<AskTakenOut>(() => {
    const landings = new Map<string, number | undefined>();
    for (const press of presses) {
      if (press === undefined) continue;
      const held = landings.get(press.askId);
      if (!landings.has(press.askId)) landings.set(press.askId, press.landedAt);
      else if (held !== undefined && (press.landedAt === undefined || press.landedAt > held)) {
        landings.set(press.askId, press.landedAt);
      }
    }
    return (askId, listedAt) => {
      if (!landings.has(askId)) return false;
      const landed = landings.get(askId);
      return landed === undefined || landed >= listedAt;
    };
  }, [presses]);
}

export interface AnswerSent {
  readonly askId: string;
  readonly at: number;
  readonly landed: boolean;
  readonly selected: readonly string[];
  readonly text: string;
}

function answerInputOf(press: AskPress): { selected: readonly string[]; text?: string } | null {
  const input: unknown = (press as AskPress & { readonly input?: unknown }).input;
  return typeof input === "object" &&
    input !== null &&
    "selected" in input &&
    Array.isArray(input.selected)
    ? (input as { selected: readonly string[]; text?: string })
    : null;
}

export function useAnswersSent(): readonly AnswerSent[] {
  const sent = useKeyedMutationState({
    filters: {
      exact: true,
      mutationKey: OUTSTANDING_ANSWER_KEY,
      predicate: ({ state }) => state.status === "pending" || state.status === "success",
    },
    select: ({ state }): AnswerSent | undefined => {
      const press = (state.variables as KeyedPress<AskPress> | undefined)?.variables;
      const input = press === undefined ? null : answerInputOf(press);
      if (press === undefined || input === null) return undefined;
      return {
        askId: press.ask.id,
        at: state.submittedAt,
        landed: state.status === "success",
        selected: input.selected,
        text: input.text ?? "",
      };
    },
  });
  return useMemo(() => sent.filter((answer) => answer !== undefined), [sent]);
}

export const AskAnswerWritesContext = createContext<OutstandingAnswerWrites | undefined>(undefined);

export const AskDeclineWritesContext = createContext<OutstandingAnswerWrites | undefined>(
  undefined
);

export const AskClarificationWritesContext = createContext<OutstandingAnswerWrites | undefined>(
  undefined
);

export const AskReplyWritesContext = createContext<OutstandingAnswerWrites | undefined>(undefined);

export function useOwnAnswerWrite<TData, TVariables extends AskPress>(
  options: OutstandingAnswerWriteOptions<TData, TVariables>
): OutstandingAnswerWrite<TVariables> {
  const drawn = useDrawn(options.drawnFor);
  const versions = useDrawn(options.versions);
  return useKeyedWrite({
    ...outstandingAnswerWrite(
      useQueryClient(),
      () => options,
      (press) =>
        drawn.current !== undefined &&
        drawn.current === options.subject?.(press) &&
        versions.current === options.about?.(press)
    ),
    drawnFor: options.drawnFor,
    onKeptRefusal: options.onKeptRefusal,
    onKeptSuccess: options.onKeptSuccess,
  });
}

export function useInboxAnswerWrite<TData, TVariables extends AskPress>(
  inbox: OutstandingAnswerWrites | undefined,
  askId: string,
  options: OutstandingAnswerWriteOptions<TData, TVariables>
): OutstandingAnswerWrite<TVariables> | undefined {
  const erased = options as unknown as OutstandingAnswerWriteOptions<unknown, AskPress>;
  const surface = useRef(erased);
  useLayoutEffect(() => {
    surface.current = erased;
  });
  const draw = inbox?.draw;
  useLayoutEffect(() => draw?.(askId, surface), [askId, draw]);
  const subject = useInboxSubject<TData>(
    inbox ?? NO_INBOX,
    askId,
    {
      drawnFor: inbox === undefined ? undefined : options.drawnFor,
      onKeptRefusal: options.onKeptRefusal,
      onKeptSuccess: options.onKeptSuccess,
    },
    inbox?.pressedBy(askId, surface) ?? false
  );
  if (inbox === undefined) return undefined;
  const { scope, variables, ...shown } = inbox.of(askId);
  return {
    ...shown,
    ...subject,
    mutate: (variables) => inbox.press(variables, surface),
    reset: () => inbox.forget(askId),
    retry: () => inbox.retry(askId, surface),
    variables: scope === options.scope ? (variables as TVariables | undefined) : undefined,
  };
}

export function useOutstandingAnswerWrite<TData, TVariables extends AskPress>(
  context: Context<OutstandingAnswerWrites | undefined>,
  askId: string,
  options: OutstandingAnswerWriteOptions<TData, TVariables>
): OutstandingAnswerWrite<TVariables> {
  const inbox = useContext(context);
  const own = useOwnAnswerWrite(
    inbox === undefined ? options : { ...options, drawnFor: undefined }
  );
  return useInboxAnswerWrite(inbox, askId, options) ?? own;
}
