import type { CardHeaderNote, CardHeaderSnooze, CardHeaderTime } from "@legion/design/compositions";

import { heldPress } from "../../components/held-press";
import { timeTitle, useTimestampWords } from "../../components/list/age";
import { type ListPanelFacts, useListControl } from "../../components/MultiSelect";
import type { HeadSnooze } from "./head-places";
import { useRefusalNote } from "./refusal-note";
import { ROW_SNOOZE_MARKS, useSnoozePick, useSnoozeWrite } from "./SnoozeControl";
import { isIndefinite } from "./snooze";

function backAt(
  until: string | null,
  words: ReturnType<typeof useTimestampWords>
): "cleared" | CardHeaderTime | null {
  if (until === null) return null;
  return isIndefinite(until) ? "cleared" : { ...words, dateTime: until };
}

export function useHeadSnooze(facts: HeadSnooze | undefined): {
  readonly notes: readonly (CardHeaderNote | undefined)[];
  readonly panel: ListPanelFacts;
  readonly snooze: CardHeaderSnooze | undefined;
} {
  const label = facts?.label ?? "";
  const until = facts?.until ?? null;
  const { going, held, left, unsnoozes, write } = useSnoozeWrite(facts?.askId, until);
  const word = going === undefined ? undefined : `${going}…`;
  const returns = backAt(
    until,
    useTimestampWords(until === null || isIndefinite(until) ? undefined : until)
  );
  const pick = `Snooze ${label}`;
  const list = useSnoozePick({
    drawn: !left && !unsnoozes,
    held,
    label: pick,
    marks: ROW_SNOOZE_MARKS,
    onPick: (picked) => write.submit(picked),
  });
  const { button, name, nameId, panel, shownId } = useListControl({
    ...list,
    children: word ?? "Snooze",
  });
  const failed = useRefusalNote("snooze", {
    discard: write.discard,
    failed: write.failed,
    pending: held,
    retry: write.retry,
    words: write.error ?? `Could not snooze ${label}.`,
  });
  const kept = useRefusalNote("snooze-kept", {
    alert: write.kept?.alert ?? false,
    discard: write.kept?.discard,
    failed: !write.failed && write.kept !== undefined,
    pending: false,
    retry: write.kept?.retry,
    words: write.kept?.note ?? "",
  });
  if (left) return { notes: [], panel: null, snooze: undefined };
  const shown = {
    says: going === undefined ? undefined : `${going} ${label}…`,
    until: returns,
  };
  const notes = [failed, kept];
  if (!unsnoozes) {
    return {
      notes,
      panel,
      snooze: {
        ...shown,
        hint: pick,
        list: { button, name, nameId, shownId },
        word: word ?? "Snooze",
      },
    };
  }
  const since =
    until === null
      ? ""
      : isIndefinite(until)
        ? ". Snoozed until you clear it"
        : `. Snoozed until ${timeTitle(new Date(until))}`;
  return {
    notes,
    panel: null,
    snooze: {
      ...shown,
      hint: `Un-snooze ${label}${since}`,
      press: {
        held,
        name: `${word ?? "Un-snooze"} ${label}`,
        onPress: heldPress(held, () => write.submit(null)).onClick,
      },
      word: word ?? "Un-snooze",
    },
  };
}
