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
  memo,
  type ReactNode,
  type RefObject,
  type SyntheticEvent,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { PositionalSlots, TextLeaf, useKept, whileShown } from "../../components/kept";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { cardHoverBorder, selectedCardBg, selectedCardBorder } from "../../theme/classes";
import { card } from "../../theme/shell-classes";
import { markHostEdit, replaceInTextarea, type TextareaEdit } from "../conversation/textarea-edit";
import { RefKindIcon } from "../refs/kind-icons";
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

/**
 * The three reference doors in an agent's live composer: `[[`, `@` and `#`, drawing the one
 * picker every other box draws (`features/refs/useRefPicker.ts`) over every kind it reaches,
 * beside the `/` that lists the session's own commands. The four are triggers of one input:
 * assistant-ui detects the trigger and navigates its rows. Enter picks a current row.
 * While a new search is pending with no selectable row, Enter sends the draft and Tab
 * keeps focus in the input. A pick replaces the trigger and the query typed after it with the
 * row's text. Rows that hold blocks or agent documents use the same parts control as other boxes
 * (`RefPartsControl`). ArrowRight opens the highlighted row's parts and ArrowLeft closes them
 * again, two keys assistant-ui leaves to the input: the composer hands them here first
 * (`ReferenceKeys`).
 *
 * Each door's list stays mounted with the composer, hidden while the door is closed
 * (`forceMount`), and draws its rows in slots (`components/kept.tsx`): a key that filters,
 * reranks or empties the rows, or closes or opens a door, removes no node from the page.
 *
 * The `/` list stays its own (`AgentThread.tsx`'s `SlashCommands`): a slash command is the
 * characters a terminal reads, not a reference, and it is serialized as the person would type
 * it rather than as an address.
 */

/** What the composer's input hands the reference doors before assistant-ui reads the key: the
 *  doors stop the one key they serve themselves, and leave every other to the composer. */
export type ReferenceKeys = (event: KeyboardEvent<HTMLTextAreaElement>) => void;

/** Refuses a press on a spare slot of a trigger list: assistant-ui's own handler, composed after
 *  the host's, runs only where the host's left the default alone (`composeEventHandlers`). */
const refusePress = (event: SyntheticEvent): void => event.preventDefault();

/**
 * What a slot of an assistant-ui trigger list gives its `Unstable_TriggerPopoverItem` while the
 * list holds no item at the slot's place (`components/kept.tsx`): the slot keeps the item it drew
 * last, so it keeps its nodes, and these take away all that item would make of it there - its
 * option role, its id, its highlight and selection, and the click and the pointer move that would
 * pick it or highlight it. The `/` list's slots take it too (`AgentThread.tsx`).
 */
export const SPARE_TRIGGER_ITEM = {
  "aria-selected": undefined,
  "data-highlighted": undefined,
  id: undefined,
  onClick: refusePress,
  onMouseMove: refusePress,
  role: undefined,
} as const;

/**
 * Writes a trigger list's pick over `[start, end)` of `box` as assistant-ui writes it - `written`,
 * and a space after it unless one follows already (`spaced`) - as an edit of the browser's own
 * (`edit`), which one undo takes back apart from what was typed before it, and leaves the caret
 * after that space, as assistant-ui does. Answers false where the browser makes no such edit, so
 * assistant-ui writes the pick, which is noted as an edit of the box's own (`markHostEdit`) that
 * one undo takes back too; and true where the edit was made or the box refused it. Each list
 * hands its own `edit`, which decides whether a pick may move the focus into the box.
 */
export function writeTriggerPick(
  box: HTMLTextAreaElement,
  start: number,
  end: number,
  written: string,
  spaced: boolean,
  edit: (box: HTMLTextAreaElement, start: number, end: number, text: string) => TextareaEdit
): boolean {
  const text = spaced ? written : `${written} `;
  const made = edit(box, start, end, text);
  if (made === "unavailable") {
    markHostEdit(box, (current) => current.slice(0, start) + text + current.slice(end));
    return false;
  }
  if (made === "made" && spaced) {
    const after = start + written.length + 1;
    box.setSelectionRange(after, after);
  }
  return true;
}

/** This box's row of the writing list: one box, one write - a message to this session. The
 *  picker reads from it whether a picked party is told (`delivers`). */
const WRITING = dispatchWritingBox("agent-live-composer", "agent-message");

/** The characters that open each door, as the picker reads them. */
function doorChars(door: RefPickerDoor): string {
  const trigger = REF_PICKER_TRIGGERS.find((candidate) => candidate.door === door);
  if (trigger === undefined) throw new Error(`no trigger opens the ${door} door`);
  return trigger.chars;
}

/** A trigger in the composer's own text: the characters that opened it, and where the first of
 *  them sits in the whole message. */
interface StandingTrigger {
  readonly chars: string;
  readonly start: number;
}

/** What the three doors' matchers keep between their readings. */
interface Doors {
  /** Whether each door's trigger stands in a written link's address, as that door's matcher
   *  last read it (`RefPickerTrigger.inAddress`). */
  readonly inAddress: Record<RefPickerDoor, boolean>;
  /** The trigger each door last opened on. */
  readonly standing: Partial<Record<RefPickerDoor, StandingTrigger>>;
  /** The trigger the reader shut, by Escape or by an empty answer, which opens no door again
   *  until the caret leaves it or another trigger is typed. It is read in the whole message's
   *  offsets, as the matchers read it. The picker's own dismissal (`useRefPicker`) reads only the
   *  door's characters and the query after them, where every trigger starts at 0, and decides the
   *  picker's rows, never whether assistant-ui's matcher opens the list again. */
  dismissed: StandingTrigger | undefined;
}

/**
 * Where this door stands open, by the picker's own rule (`readTrigger`), so the three doors
 * cannot be open at once and a door opens here exactly where it opens in every other box: at a
 * word boundary, never in a written link's words, and in its address only on a trigger typed
 * there, with the caret at the address's end. The rule reads the text on both sides of the
 * caret, so the whole message goes to it. The replaced stretch runs from the trigger's first
 * character to the caret, which is what a pick writes over. The matcher is the one reader that
 * sees the whole message and the caret, and assistant-ui hands the formatter the picked item
 * alone, so the matcher leaves in `doors` whether its door stands in a link's address, which
 * decides what a pick there writes (`insertionText`), and the trigger it opened on.
 *
 * A trigger the reader shut stays shut while they write on after it. assistant-ui shuts a list
 * by moving the caret it tracks for that list to the trigger's start, and the next keystroke
 * puts the caret back after the trigger, where the trigger would open the list again: so the
 * shut trigger opens nothing, read at that start or past it, until the caret is read anywhere
 * else or the trigger's characters are gone.
 */
function doorMatcher(door: RefPickerDoor, doors: RefObject<Doors>): Unstable_TriggerMatcher {
  return (text, _trigger, cursor) => {
    const found = readTrigger(text, cursor);
    const shut = doors.current.dismissed;
    if (shut !== undefined) {
      const same = found?.start === shut.start && found.chars === shut.chars;
      const parked = cursor === shut.start && text.startsWith(shut.chars, shut.start);
      if (same || parked) return null;
      doors.current.dismissed = undefined;
    }
    if (found === undefined || found.door !== door) return null;
    doors.current.inAddress[door] = found.inAddress;
    doors.current.standing[door] = { chars: found.chars, start: found.start };
    return { endOffset: cursor, offset: found.start, query: found.query };
  };
}

/**
 * One slot of a door's list (`PositionalSlots`, `components/kept.tsx`), for `item`, assistant-ui's
 * item at the slot's place, drawn as the picker's row for it (`row`): its kind's icon, its words,
 * what it is or where it is under them, and the control that opens its parts where it holds any.
 * While the list holds no drawn row at the slot's place the slot is hidden, and its item is the
 * last one it drew, spare (`SPARE_TRIGGER_ITEM`): no option, no id and no press.
 */
function RefSlot({
  index,
  item,
  picker,
  row,
}: {
  index: number;
  item: Unstable_TriggerItem | undefined;
  picker: RefPicker;
  /** The picker's row this item draws: its kind, and whether it holds parts. */
  row: RefPickerRow | undefined;
}): ReactNode {
  const { highlightedIndex, items } = unstable_useTriggerPopoverScopeContext();
  const kept = useKept(item);
  const shown = item === undefined ? undefined : row;
  const slot = useKept(shown === undefined ? undefined : true);
  const highlighted = shown !== undefined && highlightedIndex === index;
  const highlightedId = items[highlightedIndex]?.id;
  const element = useRef<HTMLDivElement>(null);
  useEffect(() => {
    // The highlighted row is brought into view whenever this slot comes to draw it, a row a
    // rerank moved here included, and whenever the highlighted row this slot draws is another one.
    if (!highlighted || highlightedId === undefined) return;
    // The picker is a popover with a scroll box of its own: this brings its highlighted row into
    // that box, and moves no box the page's place-keeping watches.
    element.current?.scrollIntoView?.({ block: "nearest" });
  }, [highlighted, highlightedId]);
  // A slot is first drawn for an item (`PositionalSlots`), so it always keeps one, and draws
  // nothing until the picker has drawn a row for it.
  if (kept === undefined || slot === undefined) return null;
  return (
    // The item draws as a `div` rather than assistant-ui's own button, for the reason
    // `RefPickerList`'s row is one: a row that holds parts carries the control that lists them,
    // and a button inside a button is no button at all. The item's own props - its option role,
    // its id, its highlight and the click that takes it - land on the `div`. A session's row has
    // the session's full id as its title, as `RefPickerList`'s does: its name can be the short
    // form `session:<8>…`, which two sessions may share.
    <ComposerPrimitive.Unstable_TriggerPopoverItem
      asChild
      index={index}
      item={kept.value}
      // Keeps the caret in the message, so the person types on after picking a row or opening
      // its parts.
      onMouseDown={(event) => event.preventDefault()}
      {...(slot.hidden ? SPARE_TRIGGER_ITEM : undefined)}
    >
      <div
        className={`flex min-h-11 w-full items-center gap-2 rounded-lg border px-3 py-2 text-left text-sm ${cardHoverBorder} ${
          highlighted ? `${selectedCardBg} ${selectedCardBorder}` : card
        }`}
        hidden={slot.hidden}
        ref={element}
        tabIndex={-1}
        {...whileShown(slot, {
          "data-ref-kind": shown?.kind,
          title: shown?.kind === "agent" ? shown.agent?.sessionId : undefined,
        })}
      >
        <RefSlotWords picker={picker} row={shown} />
      </div>
    </ComposerPrimitive.Unstable_TriggerPopoverItem>
  );
}

/** What a slot of a door's list (`RefSlot`) draws for `row`: its kind's icon, its words, what it
 *  is or where it is under them, the control that opens its parts, and its kind's name for
 *  assistive technology alone. */
function RefSlotWordsView({
  picker,
  row,
}: {
  picker: RefPicker;
  row: RefPickerRow | undefined;
}): ReactNode {
  return (
    <>
      <RefKindIcon kept kind={row?.kind} />
      <span className="flex min-w-0 flex-1 flex-col">
        <RefRowLabel row={row} />
        <RefRowDetail className="self-stretch" row={row} />
      </span>
      <RefPartsControl picker={picker} row={row} />
      <TextLeaf
        className="sr-only"
        text={row === undefined ? "" : ` ${REF_PICKER_DEFAULT_WORDS.kinds[row.kind]}`}
      />
    </>
  );
}

/** `RefSlotWordsView`, drawn again on a key only while it draws a row: with none it reads nothing
 *  of the picker, which assistant-ui's popover hands each slot anew on every key. */
const RefSlotWords = memo(
  RefSlotWordsView,
  (before, after) => before.row === undefined && after.row === undefined
);

/**
 * The door's own child: it tells the composer above which door is open, what has been typed
 * after it and which row assistant-ui has highlighted, so the picker reads its rows for that door
 * and ArrowRight knows whose parts to open, and it draws what the list is while it holds no rows.
 * Rendered whether the door is open or not, as every child of a trigger popover is: its notes are
 * kept, and say nothing while the door is closed (`RefPickerNotes`). A query with a space that
 * nothing answers shuts the list, and `onDismiss` keeps its trigger shut while the reader writes
 * on.
 */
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
  /** The open door's highlighted row, which only that door's own scope can read. */
  highlighted: RefObject<string | undefined>;
  onDismiss: (door: RefPickerDoor) => void;
  onQuery: (door: RefPickerDoor, query: string | undefined) => void;
  /** Writes a pick at a door into the box, or answers false where assistant-ui is to. */
  pick: (door: RefPickerDoor, item: Unstable_TriggerItem) => boolean;
  picker: RefPicker;
  pickerQuery: string | undefined;
}): ReactNode {
  const { close, highlightedIndex, items, open, query, registerSelectItemOverride } =
    unstable_useTriggerPopoverScopeContext();
  // A pick at this door is the composer's own (`pick`), and assistant-ui writes it only where
  // that one writes nothing.
  useEffect(
    () => registerSelectItemOverride((item) => pick(door, item)),
    [door, pick, registerSelectItemOverride]
  );
  useEffect(() => {
    onQuery(door, open ? query : undefined);
  }, [door, onQuery, open, query]);
  // The door going with the composer takes its rows with it.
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
  return <RefPickerNotes picker={picker} shown={open} />;
}

/**
 * The three reference triggers of the live composer. Mounted inside the composer's
 * `Unstable_TriggerPopoverRoot`, beside the `/` trigger, so one input carries four. `keys` is
 * what that input hands every key to before assistant-ui reads it, which the triggers fill.
 */
export function ReferenceTriggers({
  input,
  keys,
}: {
  /** The composer's box, which a pick writes into. */
  input: RefObject<HTMLTextAreaElement | null>;
  keys: RefObject<ReferenceKeys | null>;
}): ReactNode {
  /** The door the input has open and what has been typed after it, as the open door's own
   *  child reports it. */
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
  // What the picker reads its own trigger from: the door's characters and the query typed after
  // them, which is the draft as far as a reference is concerned. The composer holds the rest of
  // the message, and a pick replaces the trigger and its query alone (`pick`).
  const text = opened === undefined ? "" : `${doorChars(opened.door)}${opened.query}`;
  const picker = useRefPicker({
    caret: text.length,
    delivers: WRITING.delivers,
    enabled: opened !== undefined,
    text,
  });

  // Each row by its id: assistant-ui's items carry an item's words alone, and what a row writes
  // and whether it holds parts are the picker's row's.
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
  // One matcher per door, built once: a fresh one on every render would be a fresh detection on
  // every render. Each leaves here whether its door stands in a link's address and the trigger
  // it opened on, and all three keep the trigger the reader shut shut.
  const doors = useRef<Doors>({
    dismissed: undefined,
    inAddress: { all: false, issues: false, parties: false },
    standing: {},
  });
  const matchers = useMemo<Record<RefPickerDoor, Unstable_TriggerMatcher>>(
    () => ({
      all: doorMatcher("all", doors),
      issues: doorMatcher("issues", doors),
      parties: doorMatcher("parties", doors),
    }),
    []
  );
  // The trigger an empty answer shut is the one its door opened on.
  const onDismiss = useCallback((door: RefPickerDoor) => {
    doors.current.dismissed = doors.current.standing[door];
  }, []);
  // What each row writes, by the one rule every box writes a pick by: a party as a link naming
  // it, every other kind as its bare address, and any kind as its bare address where its door
  // stands in a link's address.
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

  // A pick is an edit of the browser's own in the box (`replaceInTextarea`), which one undo takes
  // back apart from what was typed before it: assistant-ui's own pick writes the composer's text,
  // which the browser's undo does not see. It writes what assistant-ui writes, over the stretch
  // assistant-ui writes over - the row's text, and a space after it unless one follows already,
  // over the trigger and the query typed up to the caret - and leaves the caret after that space,
  // as assistant-ui does. Where the browser makes no such edit, assistant-ui writes the pick.
  const pick = useCallback(
    (door: RefPickerDoor, item: Unstable_TriggerItem): boolean => {
      const box = input.current;
      if (box === null) return false;
      const { selectionStart: caret, value } = box;
      const found = readTrigger(value, caret);
      if (found?.door !== door) return false;
      return writeTriggerPick(
        box,
        found.start,
        caret,
        formatters[door].serialize(item),
        value.startsWith(" ", caret),
        replaceInTextarea
      );
    },
    [formatters, input]
  );

  // ArrowRight opens the highlighted row's parts and ArrowLeft closes them, as they do in every
  // other box (`useRefPicker`'s `pressKey`). assistant-ui reads neither key, so the input would
  // move its caret instead; the composer hands them here first, and each is stopped only where
  // there are parts to open or to close. The handler reads the newest picker and rows when the
  // key comes.
  const highlighted = useRef<string | undefined>(undefined);
  const pickerNow = useRef(picker);
  pickerNow.current = picker;
  const rowsNow = useRef(rows);
  rowsNow.current = rows;
  useEffect(() => {
    keys.current = (event) => {
      // A composition's keys are the input method's: its arrows move between the word's segments.
      if (inputMethodKey(event)) {
        // assistant-ui skips a key marked `isComposing` itself, but not Safari's confirming
        // Enter, which carries only the IME key code 229. Its default is prevented, so the
        // library's own key handler never runs: Radix's `composeEventHandlers` skips it after a
        // host `onKeyDown` that prevented the default. No other composition key is prevented:
        // Chrome's first key of a composition (`Process`) carries the same code, and preventing
        // it stops the input method. Safari's confirming Escape is out of this handler's reach:
        // the library reads Escape on a capture listener of the document, which runs first.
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
      // Escape shuts the open list, which assistant-ui has already done by the time this handler
      // runs, and leaves the trigger the reader typed: the trigger at the input's own caret,
      // which assistant-ui's close does not move, is the one to keep shut.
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
          className={`absolute right-0 bottom-full left-0 z-10 mb-2 flex max-h-72 flex-col gap-1 overflow-y-auto rounded-lg border p-1 shadow-lg ${card}`}
          // The list stays mounted, hidden, while its door is closed, and its rows are slots.
          forceMount
          isLoading={picker.state === "loading"}
          key={chars}
          matcher={matchers[door]}
        >
          <ComposerPrimitive.Unstable_TriggerPopover.Directive formatter={formatters[door]} />
          <ComposerPrimitive.Unstable_TriggerPopoverItems className="contents" forceMount>
            {(shown) => (
              <PositionalSlots
                count={shown.length}
                slot={(index) => {
                  const item: Unstable_TriggerItem | undefined = shown[index];
                  return (
                    <RefSlot
                      index={index}
                      item={item}
                      picker={picker}
                      row={item === undefined ? undefined : rows.get(item.id)}
                    />
                  );
                }}
              />
            )}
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
    </>
  );
}
