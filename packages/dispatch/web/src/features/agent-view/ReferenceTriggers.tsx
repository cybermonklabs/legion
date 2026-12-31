import {
  ComposerPrimitive,
  type Unstable_DirectiveFormatter,
  type Unstable_TriggerItem,
  type Unstable_TriggerMatcher,
  unstable_useTriggerPopoverScopeContext,
} from "@assistant-ui/react";
import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { roomOver } from "../../components/focus-place";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { cardHoverBorder, selectedCardBg, selectedCardBorder } from "../../theme/classes";
import { card } from "../../theme/shell-classes";
import {
  refusesTyping,
  replaceInTextarea,
  replaceInTextareaOrNote,
  type TextareaEditor,
} from "../conversation/textarea-edit";
import { dateInsertion } from "../refs/date-mention";
import { RefKindIcon } from "../refs/kind-icons";
import { LazyDateMentionPicker, type OpenDateMention } from "../refs/LazyDateMentionPicker";
import { showInList } from "../refs/list-under-field";
import { RefPartsControl, RefPickerNotes, RefRowDetail, RefRowLabel } from "../refs/RefPickerList";
import {
  insertionText,
  REF_PICKER_DEFAULT_WORDS,
  REF_PICKER_TRIGGERS,
  type RefPickerDoor,
  type RefPickerRow,
  readTrigger,
} from "../refs/ref-picker";
import { type RefPicker, useRefPicker } from "../refs/useRefPicker";

export type ReferenceKeys = (event: KeyboardEvent<HTMLTextAreaElement>) => void;

export function writeTriggerPick(
  box: HTMLTextAreaElement,
  start: number,
  end: number,
  written: string,
  spaced: boolean,
  edit: TextareaEditor
): boolean {
  const text = spaced ? written : `${written} `;
  const last = box.value.length - (end - start) + text.length;
  const settled = { end: last, start: last };
  return replaceInTextareaOrNote(box, start, end, text, settled, edit) !== "unavailable";
}

const WRITING = dispatchWritingBox("agent-live-composer", "agent-message");

const EDGE_PX = 8;

function isSeenIn(list: HTMLElement, row: HTMLElement): boolean {
  const { bottom, top } = list.getBoundingClientRect();
  const at = row.getBoundingClientRect();
  return at.bottom > top && at.top < bottom;
}

function keepInSight(list: HTMLElement | null): (() => void) | undefined {
  if (list === null) return undefined;
  const fit = () => {
    const chosen = list.querySelector<HTMLElement>('[role="option"][aria-selected="true"]');
    const seen = chosen !== null && isSeenIn(list, chosen);
    list.style.setProperty("--available-height", `${roomOver(list) - EDGE_PX}px`);
    if (seen) showInList(chosen);
  };
  fit();
  const sizes = new ResizeObserver(fit);
  if (list.offsetParent !== null) sizes.observe(list.offsetParent);
  window.addEventListener("resize", fit);
  return () => {
    sizes.disconnect();
    window.removeEventListener("resize", fit);
  };
}

function doorChars(door: RefPickerDoor): string {
  const trigger = REF_PICKER_TRIGGERS.find((candidate) => candidate.door === door);
  if (trigger === undefined) throw new Error(`no trigger opens the ${door} door`);
  return trigger.chars;
}

interface StandingTrigger {
  readonly chars: string;
  readonly start: number;
}

interface Doors {
  readonly inAddress: Record<RefPickerDoor, boolean>;
  readonly standing: Partial<Record<RefPickerDoor, StandingTrigger>>;
  dismissed: StandingTrigger | undefined;
}

function doorMatcher(
  door: RefPickerDoor,
  doors: RefObject<Doors>,
  input: RefObject<HTMLTextAreaElement | null>
): Unstable_TriggerMatcher {
  return (text, _trigger, cursor) => {
    const box = input.current;
    const draft = box?.value ?? text;
    const caret = Math.min(cursor, box?.selectionStart ?? cursor);
    const found = readTrigger(draft, caret);
    const shut = doors.current.dismissed;
    if (shut !== undefined) {
      const same = found?.start === shut.start && found.chars === shut.chars;
      const parked = caret === shut.start && draft.startsWith(shut.chars, shut.start);
      if (same || parked) return null;
      doors.current.dismissed = undefined;
    }
    if (found === undefined || found.door !== door) return null;
    doors.current.inAddress[door] = found.inAddress;
    doors.current.standing[door] = { chars: found.chars, start: found.start };
    return { endOffset: caret, offset: found.start, query: found.query };
  };
}

function RefRow({
  index,
  item,
  picker,
  row,
}: {
  index: number;
  item: Unstable_TriggerItem;
  picker: RefPicker;
  row: RefPickerRow;
}): ReactNode {
  const highlighted = unstable_useTriggerPopoverScopeContext().highlightedIndex === index;
  const shownAt = highlighted ? index : undefined;
  const element = useRef<HTMLDivElement>(null);
  useEffect(() => {
    // that box, and moves no box the page's place-keeping watches.
    if (shownAt !== undefined) element.current?.scrollIntoView?.({ block: "nearest" });
  }, [shownAt]);
  return (
    <ComposerPrimitive.Unstable_TriggerPopoverItem asChild index={index} item={item}>
      <div
        aria-selected={highlighted}
        className={`flex min-h-11 w-full items-center gap-2 rounded-lg border px-3 py-2 text-left text-sm ${cardHoverBorder} ${
          highlighted ? `${selectedCardBg} ${selectedCardBorder}` : card
        }`}
        data-ref-kind={row.kind}
        onMouseDown={(event) => event.preventDefault()}
        ref={element}
        role="option"
        tabIndex={-1}
        title={row.kind === "agent" ? row.agent?.sessionId : undefined}
      >
        <RefKindIcon kind={row.kind} />
        <span className="flex min-w-0 flex-1 flex-col">
          <RefRowLabel row={row} />
          <RefRowDetail className="self-stretch" row={row} />
        </span>
        <RefPartsControl picker={picker} row={row} />
        {row.kind === "date" ? null : (
          <span className="sr-only"> {REF_PICKER_DEFAULT_WORDS.kinds[row.kind]}</span>
        )}
      </div>
    </ComposerPrimitive.Unstable_TriggerPopoverItem>
  );
}

function refRows(
  items: readonly Unstable_TriggerItem[],
  rows: ReadonlyMap<string, RefPickerRow>,
  picker: RefPicker
): ReactNode[] {
  return items.map((item, index) => {
    const row = rows.get(item.id);
    return row === undefined ? null : (
      <RefRow index={index} item={item} key={item.id} picker={picker} row={row} />
    );
  });
}

function DoorBody({
  door,
  highlighted,
  onDismiss,
  onQuery,
  pick,
  picker,
  pickerQuery,
}: {
  door: RefPickerDoor;
  highlighted: RefObject<string | undefined>;
  onDismiss: (door: RefPickerDoor) => void;
  onQuery: (door: RefPickerDoor, query: string | undefined) => void;
  pick: (door: RefPickerDoor, item: Unstable_TriggerItem) => boolean;
  picker: RefPicker;
  pickerQuery: string | undefined;
}): ReactNode {
  const { close, highlightedIndex, items, open, query, registerSelectItemOverride } =
    unstable_useTriggerPopoverScopeContext();
  useEffect(
    () => registerSelectItemOverride((item) => pick(door, item)),
    [door, pick, registerSelectItemOverride]
  );
  useEffect(() => {
    onQuery(door, open ? query : undefined);
  }, [door, onQuery, open, query]);
  useEffect(() => () => onQuery(door, undefined), [door, onQuery]);
  useLayoutEffect(() => {
    if (!open) return;
    if (pickerQuery === query && !picker.open) {
      highlighted.current = undefined;
      onDismiss(door);
      close();
      return;
    }
    highlighted.current = items[highlightedIndex]?.id;
  }, [
    close,
    door,
    highlighted,
    highlightedIndex,
    items,
    onDismiss,
    open,
    picker.open,
    pickerQuery,
    query,
  ]);
  if (!open) return null;
  return <RefPickerNotes picker={picker} />;
}

export function ReferenceTriggers({
  input,
  keys,
}: {
  input: RefObject<HTMLTextAreaElement | null>;
  keys: RefObject<ReferenceKeys | null>;
}): ReactNode {
  const [dateRequest, setDateRequest] = useState<OpenDateMention>();
  const [opened, setOpened] = useState<{ door: RefPickerDoor; query: string } | undefined>(
    undefined
  );
  const onQuery = useCallback((door: RefPickerDoor, query: string | undefined) => {
    setOpened((current) => {
      if (query === undefined) return current?.door === door ? undefined : current;
      if (current?.door === door && current.query === query) return current;
      return { door, query };
    });
  }, []);
  const text = opened === undefined ? "" : `${doorChars(opened.door)}${opened.query}`;
  const picker = useRefPicker({
    caret: text.length,
    delivers: WRITING.delivers,
    enabled: opened !== undefined,
    onDatePick: () => {
      const box = input.current;
      if (box === null) return false;
      const before = box.value;
      const end = box.selectionStart;
      const found = readTrigger(before, end);
      if (found?.door !== "parties" || found.inAddress) return false;
      const range = { end, start: found.start, trigger: before.slice(found.start, end) };
      doors.current.dismissed = { chars: found.chars, start: found.start };
      setDateRequest({
        anchor: box,
        focus: box,
        onPick: (date) => {
          if (!box.isConnected || box.value !== before || refusesTyping(box)) return false;
          const { start, text } = dateInsertion(date, range);
          return writeTriggerPick(
            box,
            start,
            end,
            text,
            before.startsWith(" ", end),
            replaceInTextarea
          );
        },
      });
      return true;
    },
    text,
  });

  const rows = useMemo(
    () => new Map(picker.rows.filter((row) => !row.held).map((row) => [row.id, row])),
    [picker.rows]
  );
  const items = useMemo<Unstable_TriggerItem[]>(
    () =>
      [...rows.values()].map((row) => ({
        id: row.id,
        label: row.label,
        type: row.kind,
        ...(row.detail === "" ? {} : { description: row.detail }),
      })),
    [rows]
  );
  const adapter = useMemo(
    () => ({ categories: () => [], categoryItems: () => [], search: () => items }),
    [items]
  );
  const doors = useRef<Doors>({
    dismissed: undefined,
    inAddress: { all: false, issues: false, parties: false },
    standing: {},
  });
  const matchers = useMemo<Record<RefPickerDoor, Unstable_TriggerMatcher>>(
    () => ({
      all: doorMatcher("all", doors, input),
      issues: doorMatcher("issues", doors, input),
      parties: doorMatcher("parties", doors, input),
    }),
    [input]
  );
  const onDismiss = useCallback((door: RefPickerDoor) => {
    doors.current.dismissed = doors.current.standing[door];
  }, []);
  const formatters = useMemo<Record<RefPickerDoor, Unstable_DirectiveFormatter>>(() => {
    const formatter = (door: RefPickerDoor): Unstable_DirectiveFormatter => ({
      parse: (value: string) => [{ kind: "text" as const, text: value }],
      serialize: (item: Unstable_TriggerItem) => {
        const row = rows.get(item.id);
        return row === undefined
          ? item.label
          : insertionText(row, { inAddress: doors.current.inAddress[door] });
      },
    });
    return { all: formatter("all"), issues: formatter("issues"), parties: formatter("parties") };
  }, [rows]);

  const pick = useCallback(
    (door: RefPickerDoor, item: Unstable_TriggerItem): boolean => {
      const box = input.current;
      if (box === null) return false;
      const { selectionStart: caret, value } = box;
      const found = readTrigger(value, caret);
      if (found?.door !== door) return false;
      if (rows.get(item.id)?.kind === "date") {
        pickerNow.current.take(item.id);
        return true;
      }
      return writeTriggerPick(
        box,
        found.start,
        caret,
        formatters[door].serialize(item),
        value.startsWith(" ", caret),
        replaceInTextarea
      );
    },
    [formatters, input, rows]
  );

  const highlighted = useRef<string | undefined>(undefined);
  const pickerNow = useRef(picker);
  pickerNow.current = picker;
  const rowsNow = useRef(rows);
  rowsNow.current = rows;
  useEffect(() => {
    keys.current = (event) => {
      if (inputMethodKey(event)) {
        const { isComposing, keyCode } = event.nativeEvent;
        if (event.key === "Enter" && !isComposing && keyCode === 229) event.preventDefault();
        return;
      }
      if (
        pickerNow.current.selectionPending &&
        !event.shiftKey &&
        (event.key === "Enter" || event.key === "Tab")
      ) {
        event.stopPropagation();
        event.preventDefault();
        if (event.key === "Enter") {
          event.currentTarget.form?.requestSubmit();
        }
        return;
      }
      if (event.key === "Escape") {
        const { selectionStart, value } = event.currentTarget;
        const found = readTrigger(value, selectionStart);
        if (found !== undefined) {
          doors.current.dismissed = { chars: found.chars, start: found.start };
        }
        return;
      }
      if (event.key === "ArrowLeft") {
        if (pickerNow.current.pressKey("ArrowLeft").action !== "ignored") event.preventDefault();
        return;
      }
      const id = highlighted.current;
      if (event.key !== "ArrowRight" || id === undefined) return;
      if (rowsNow.current.get(id)?.parts === undefined) return;
      event.preventDefault();
      pickerNow.current.openParts(id);
    };
    return () => {
      keys.current = null;
    };
  }, [keys]);

  return (
    <>
      {REF_PICKER_TRIGGERS.map(({ chars, door }) => (
        <ComposerPrimitive.Unstable_TriggerPopover
          adapter={adapter}
          aria-label="References"
          char={chars}
          className={`absolute right-0 bottom-full left-0 z-(--layer-popup) mb-2 flex max-h-[min(18rem,var(--available-height))] flex-col gap-1 overflow-y-auto rounded-lg border p-1 shadow-lg ${card}`}
          isLoading={picker.state === "loading"}
          key={chars}
          matcher={matchers[door]}
          ref={keepInSight}
        >
          <ComposerPrimitive.Unstable_TriggerPopover.Directive formatter={formatters[door]} />
          <ComposerPrimitive.Unstable_TriggerPopoverItems className="contents">
            {(shown) => refRows(shown, rows, picker)}
          </ComposerPrimitive.Unstable_TriggerPopoverItems>
          <DoorBody
            door={door}
            highlighted={highlighted}
            onDismiss={onDismiss}
            onQuery={onQuery}
            pick={pick}
            picker={picker}
            pickerQuery={opened?.door === door ? opened.query : undefined}
          />
        </ComposerPrimitive.Unstable_TriggerPopover>
      ))}
      {dateRequest === undefined ? null : (
        <LazyDateMentionPicker request={dateRequest} onClose={() => setDateRequest(undefined)} />
      )}
    </>
  );
}
