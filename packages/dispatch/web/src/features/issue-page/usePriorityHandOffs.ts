import type { Issue, IssueDetails, UpdateIssueInput } from "@legion/contracts";
import { useQueryClient } from "@tanstack/react-query";
import { type RefCallback, type RefObject, useRef } from "react";
import { useFocusHandOff } from "../../hooks/useFocusHandOff";
import { priorityTriggerName } from "../priorities/IssuePriorityLine";
import { endedWithoutVerdict } from "../writes/keyed-write";
import type { KeyedPress } from "../writes/useKeyedWrite";
import { firstUsable } from "./usable-control";

type AdvancesSave = KeyedPress<Pick<UpdateIssueInput, "advances" | "advances_revision">>;

function advancesSent(press: unknown): readonly string[] | undefined {
  const save = press as Partial<AdvancesSave> | undefined;
  return typeof save?.variables?.advances_revision === "number"
    ? (save.variables.advances ?? undefined)
    : undefined;
}

function sameMembers<T>(a: readonly T[], b: readonly T[], same: (x: T, y: T) => boolean): boolean {
  return a.length === b.length && a.every((x) => b.some((y) => same(x, y)));
}

export function usePriorityHandOffs(
  issue: Pick<IssueDetails, "advances" | "advances_revision" | "key">,
  developmentHeading: RefObject<HTMLElement | null>
): {
  readonly addRow: RefObject<HTMLDivElement | null>;
  readonly advancesValue: RefObject<HTMLDivElement | null>;
  readonly besideAddLeft: RefCallback<HTMLElement>;
  readonly rowLeft: RefCallback<HTMLElement>;
} {
  const queryClient = useQueryClient();
  const advancesValue = useRef<HTMLDivElement>(null);
  const addRow = useRef<HTMLDivElement>(null);
  const triggerIn = (box: HTMLDivElement | null, adds: boolean) =>
    box?.querySelector<HTMLElement>(
      `[aria-label="${CSS.escape(priorityTriggerName(issue.key, adds))}"]`
    );
  const movedByOwnWrite = (): boolean => {
    const newest = queryClient
      .getMutationCache()
      .findAll({ predicate: (mutation) => advancesSent(mutation.state.variables) !== undefined })
      .at(-1);
    const sent = advancesSent(newest?.state.variables);
    const drawn = issue.advances ?? [];
    const own = drawn.filter((entry) => !entry.inherited).map((entry) => entry.id);
    const sameSet = sent !== undefined && sameMembers(sent, own, (x, y) => x === y);
    if (newest === undefined || !sameSet) return false;
    if (newest.state.status === "pending") return true;
    if (newest.state.status === "error") return endedWithoutVerdict(newest.state.error);
    const answer = newest.state.data as
      | Pick<Issue, "advances" | "advances_revision" | "key">
      | null
      | undefined;
    const answered = answer?.advances ?? [];
    return (
      newest.state.status === "success" &&
      (answer == null ||
        (answer.key === issue.key &&
          answer.advances_revision === issue.advances_revision &&
          sameMembers(answered, drawn, (x, y) => x.id === y.id && x.inherited === y.inherited)))
    );
  };
  const besideAddLeft = useFocusHandOff(() =>
    movedByOwnWrite()
      ? firstUsable(
          triggerIn(advancesValue.current, false),
          advancesValue.current?.querySelector<HTMLElement>("a[href]")
        )
      : null
  );
  const rowLeft = useFocusHandOff(() =>
    movedByOwnWrite()
      ? firstUsable(triggerIn(addRow.current, true), developmentHeading.current)
      : null
  );
  return { addRow, advancesValue, besideAddLeft, rowLeft };
}
