import { useCallback, useEffect, useReducer, useRef, useState } from "react";

import type { Issue } from "../../api/types";
import { pressForLaterWrite, type WaitingWrite } from "../../components/focus-place";
import { useSubmitGuard } from "../../hooks/useSubmitGuard";

export type IssueUpdateInput = Partial<Pick<Issue, "parent" | "route" | "status" | "title">>;

export interface IssueUpdateMutation {
  mutate: (input: IssueUpdateInput) => void;
  retry: () => void;
  variables: IssueUpdateInput | undefined;
}

export interface IssueDrafts {
  discardTitle: () => void;
  discardRoute: () => void;
  discardParent: () => void;
  onIssueSettled: (error: unknown) => void;
  onIssueSuccess: (next: Issue, input: IssueUpdateInput) => void;
  requestParentSubmit: () => boolean;
  requestRouteSubmit: () => boolean;
  requestStatusSubmit: (status: string) => boolean;
  requestTitleSubmit: () => boolean;
  retry: () => void;
  parent: string;
  parentDirty: boolean;
  route: string;
  routeDirty: boolean;
  routeIsValid: boolean;
  title: string;
  titleDirty: boolean;
  titleError: string | null;
  titleQueued: boolean;
  writeParent: (next: string) => void;
  writeRoute: (next: string) => void;
  writeTitle: (next: string) => void;
}

const routePattern = /^(role:[a-z0-9-]+|session:[0-9a-f-]{16,})$/;

type Own = "issue" | "typed" | "ended";

interface FieldState {
  server: string;
  out: string | null;
  draft: string;
  own: Own;
  queued: string | null;
}

interface FieldRules {
  normalize: (text: string) => string;
  valid: (value: string) => boolean;
  wire: (value: string) => IssueUpdateInput;
}

type Field = "title" | "route" | "parent";

type FieldEvent =
  | { type: "write"; text: string }
  | { type: "request"; closed: boolean }
  | { type: "discard" }
  | { type: "sent"; value: string }
  | { type: "server"; value: string }
  | { type: "settled"; landed: boolean };

const fieldRules: Readonly<Record<Field, FieldRules>> = {
  title: {
    normalize: (text) => text.trim(),
    valid: (value) => value !== "",
    wire: (title) => ({ title }),
  },
  route: {
    normalize: (text) => text,
    valid: (value) => value === "" || routePattern.test(value),
    wire: (route) => ({ route }),
  },
  parent: {
    normalize: (text) => text.trim(),
    valid: () => true,
    wire: (parent) => ({ parent: parent === "" ? null : parent }),
  },
};
const fields: readonly Field[] = ["title", "route", "parent"];

const reference = (state: FieldState): string => state.out ?? state.server;

const changed = (rules: FieldRules, state: FieldState): boolean =>
  rules.normalize(state.draft) !== reference(state);

const dropQueuedReference = (state: FieldState): FieldState =>
  state.queued === reference(state) ? { ...state, queued: null } : state;

const ownAtReference = (state: FieldState): Own => (state.out === null ? "issue" : "ended");

const putBack = (state: FieldState): FieldState => ({
  ...state,
  draft: reference(state),
  own: ownAtReference(state),
  queued: null,
});

type RequestOutcome = "queued" | "unchanged" | "refused";

function requestOutcome(rules: FieldRules, state: FieldState, closed: boolean): RequestOutcome {
  if (closed || !rules.valid(rules.normalize(state.draft))) return "refused";
  return changed(rules, state) ? "queued" : "unchanged";
}

function reduceField(rules: FieldRules, state: FieldState, event: FieldEvent): FieldState {
  switch (event.type) {
    case "write": {
      const back = state.queued === null && event.text === reference(state);
      return { ...state, draft: event.text, own: back ? ownAtReference(state) : "typed" };
    }
    case "request": {
      const outcome = requestOutcome(rules, state, event.closed);
      if (outcome === "queued") {
        const value = rules.normalize(state.draft);
        return { ...state, draft: value, own: "ended", queued: value };
      }
      if (outcome === "refused") return { ...state, queued: null };
      return putBack(state);
    }
    case "discard":
      return putBack(state);
    case "sent":
      return { ...state, out: event.value, queued: null };
    case "server": {
      const follows = state.out === null && state.own === "issue";
      return dropQueuedReference({
        ...state,
        draft: follows ? event.value : state.draft,
        server: event.value,
      });
    }
    case "settled": {
      if (state.out === null) return state;
      const took = event.landed && state.draft === state.out;
      const next = dropQueuedReference({
        ...state,
        draft: took ? state.server : state.draft,
        out: null,
      });
      const back = next.queued === null && !changed(rules, next) && (took || state.own === "ended");
      return back ? { ...next, own: "issue" } : next;
    }
  }
}

const fieldAt = (value: string): FieldState => ({
  server: value,
  out: null,
  draft: value,
  own: "issue",
  queued: null,
});

export function useIssueDrafts(issue: Issue, updateIssue: IssueUpdateMutation): IssueDrafts {
  const states = useRef<Record<Field, FieldState>>({
    title: fieldAt(issue.title),
    route: fieldAt(issue.route ?? ""),
    parent: fieldAt(issue.parent ?? ""),
  });
  const [, drawAgain] = useReducer((count: number) => count + 1, 0);
  const [titleError, setTitleError] = useState<string | null>(null);
  const updateIssueGuard = useSubmitGuard();
  const waits = useRef<Partial<Record<Field, WaitingWrite>>>({});
  const waitWith = useCallback((field: Field, wait?: WaitingWrite) => {
    waits.current[field]?.end();
    waits.current[field] = wait;
  }, []);

  const apply = useCallback((field: Field, event: FieldEvent) => {
    const state = states.current[field];
    const next = reduceField(fieldRules[field], state, event);
    if (
      next.server === state.server &&
      next.out === state.out &&
      next.draft === state.draft &&
      next.own === state.own &&
      next.queued === state.queued
    ) {
      return;
    }
    states.current[field] = next;
    if (next.queued === null && event.type !== "sent") waitWith(field);
    drawAgain();
  }, [waitWith]);

  function drainPendingSubmits(): void {
    for (const field of fields) {
      const value = states.current[field].queued;
      if (value === null) continue;
      updateIssueGuard.guard(() => {
        apply(field, { type: "sent", value });
        const send = () => updateIssue.mutate(fieldRules[field].wire(value));
        const wait = waits.current[field];
        if (wait === undefined) send();
        else wait.write(send);
        waitWith(field);
      });
      return;
    }
  }

  function submit(field: Field): RequestOutcome {
    const closed = issue.closed_at !== null;
    const outcome = requestOutcome(fieldRules[field], states.current[field], closed);
    if (outcome === "queued") waitWith(field, pressForLaterWrite());
    apply(field, { type: "request", closed });
    if (outcome === "queued") drainPendingSubmits();
    return outcome;
  }

  const requestTitleSubmit = () => {
    const outcome = submit("title");
    setTitleError(outcome === "refused" ? "Title is required." : null);
    return outcome === "queued";
  };
  const requestRouteSubmit = () => submit("route") === "queued";
  const requestParentSubmit = () => submit("parent") === "queued";

  const onIssueSuccess = (next: Issue, input: IssueUpdateInput) => {
    for (const field of fields) {
      const carried = input[field];
      const value = (carried === undefined ? next[field] : carried) ?? "";
      apply(field, { type: "server", value });
    }
  };
  const onIssueSettled = (error: unknown) => {
    for (const field of fields) apply(field, { type: "settled", landed: error === null });
    updateIssueGuard.release();
    if (error === null) {
      drainPendingSubmits();
    }
  };
  const retry = () => {
    const { variables } = updateIssue;
    if (variables?.title !== undefined) {
      requestTitleSubmit();
      drainPendingSubmits();
      return;
    }
    if (variables?.route !== undefined) {
      requestRouteSubmit();
      drainPendingSubmits();
      return;
    }
    if (variables?.parent !== undefined) {
      requestParentSubmit();
      drainPendingSubmits();
      return;
    }
    updateIssueGuard.retryLast(updateIssue);
  };
  const discardTitle = () => {
    apply("title", { type: "discard" });
    setTitleError(null);
  };
  const discardRoute = () => apply("route", { type: "discard" });
  const discardParent = () => apply("parent", { type: "discard" });
  const writeTitle = (next: string) => {
    apply("title", { type: "write", text: next });
    setTitleError(null);
  };
  const writeRoute = (next: string) => apply("route", { type: "write", text: next });
  const writeParent = (next: string) => apply("parent", { type: "write", text: next });
  const requestStatusSubmit = (status: string): boolean =>
    updateIssueGuard.guard(() => updateIssue.mutate({ status }));

  useEffect(() => {
    apply("title", { type: "server", value: issue.title });
  }, [apply, issue.title]);
  useEffect(() => {
    apply("route", { type: "server", value: issue.route ?? "" });
  }, [apply, issue.route]);
  useEffect(() => {
    apply("parent", { type: "server", value: issue.parent ?? "" });
  }, [apply, issue.parent]);

  const { title, route, parent } = states.current;
  return {
    discardTitle,
    discardRoute,
    discardParent,
    onIssueSettled,
    onIssueSuccess,
    requestParentSubmit,
    requestRouteSubmit,
    requestTitleSubmit,
    retry,
    parent: parent.draft,
    parentDirty: changed(fieldRules.parent, parent),
    route: route.draft,
    routeDirty: changed(fieldRules.route, route),
    routeIsValid: fieldRules.route.valid(route.draft),
    title: title.draft,
    requestStatusSubmit,
    titleDirty: changed(fieldRules.title, title),
    titleError,
    titleQueued: title.queued !== null,
    writeParent,
    writeRoute,
    writeTitle,
  };
}
