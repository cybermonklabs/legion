import { Button } from "@legion/design/ui";
import { type ReactNode, type RefCallback, useCallback } from "react";

import { focusableIn, isIdle, ownStopOf } from "../../components/focus-place";
import { useHandOn } from "../../hooks/useFocusHandOff";
import {
  dangerText,
  pressClearance,
  pressClearanceStack,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { discardWrite } from "./discard-write";
import { endedWithoutVerdict, SendInterruptedError } from "./keyed-write";
import { useItemPress } from "./second-press";
import { useWriteSelection, useWrites } from "./useWrites";
import { EVERY_WRITE } from "./write-groups";
import type { Write } from "./write-rows";
import type { Writes } from "./write-store";
import { DISCARD_LABEL, notConfirmedRowText } from "./write-words";

function keptWrites(rows: readonly Write[]): readonly Write[] {
  return rows.filter(
    (row) => row.login !== undefined && row.presentation !== "quiet" && row.status !== "made"
  );
}

function controlsNearestFirst(row: HTMLElement): readonly HTMLElement[] {
  const section = row.closest("section");
  const scope = section?.parentElement?.closest("main") ?? section?.parentElement;
  if (section === null || scope == null) return [];
  const controls = focusableIn(scope).filter((control) => !row.contains(control));
  const isAfter = (control: HTMLElement) =>
    (row.compareDocumentPosition(control) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
  const onward = [
    ...controls.filter(isAfter),
    ...controls.filter((control) => !isAfter(control)).reverse(),
  ];
  return [
    ...onward.filter((control) => section.contains(control)),
    ...onward.filter((control) => !section.contains(control)),
  ];
}

interface RowLeft {
  readonly byKey: boolean;
  readonly id: string;
  readonly list: HTMLElement | null;
  readonly near: readonly HTMLElement[];
}

function stopNear({ byKey, list, near }: RowLeft): HTMLElement | undefined {
  const drawn = near.filter((control) => control.isConnected);
  if (byKey) return drawn[0];
  return list?.isConnected === true ? ownStopOf(list) : drawn.find(isIdle);
}

function useRowFocusKept(): RefCallback<HTMLElement> {
  const handOn = useHandOn<RowLeft>(
    (row) =>
      document.querySelector<HTMLElement>(`[data-kept-write="${row.id}"] button`) ?? stopNear(row)
  );
  return useCallback(
    (row: HTMLElement | null) => {
      const id = row?.dataset.keptWrite;
      if (row === null || id === undefined) return undefined;
      return () => {
        const { activeElement } = document;
        if (activeElement === null || !row.contains(activeElement)) return;
        handOn({
          byKey: activeElement.matches(":focus-visible"),
          id,
          list: row.closest("section"),
          near: controlsNearestFirst(row),
        });
      };
    },
    [handOn]
  );
}

function KeptRow({
  row,
  rowRef,
  writes,
}: {
  readonly row: Write;
  readonly rowRef: RefCallback<HTMLElement>;
  readonly writes: Writes;
}): ReactNode {
  const press = useItemPress(`write ${row.id}`);
  return (
    <li
      className={`flex min-h-8 flex-wrap items-center gap-x-2 gap-y-1 ${pressClearance}`}
      data-kept-write={row.id}
      ref={rowRef}
    >
      {row.status === "refused" ? (
        <>
          <span className={`min-w-0 flex-1 ${dangerText}`}>
            {endedWithoutVerdict(row.refusal) && !(row.refusal instanceof SendInterruptedError)
              ? notConfirmedRowText(row.label, row.made)
              : `${row.label} — Not saved`}
          </span>
          <Button
            data-acts-at-once=""
            onClick={() => press.cancel(() => discardWrite(writes, row))}
            variant="secondary-compact"
          >
            {DISCARD_LABEL}
          </Button>
        </>
      ) : (
        <span className="min-w-0 flex-1">{row.label}</span>
      )}
    </li>
  );
}

function WriteList({
  name,
  rowRef,
  rows,
  words,
  wordsId,
}: {
  readonly name: string;
  readonly rowRef: RefCallback<HTMLElement>;
  readonly rows: readonly Write[];
  readonly words: (login: string | undefined) => string;
  readonly wordsId?: string;
}): ReactNode {
  const writes = useWrites();
  const [first] = rows;
  if (first === undefined) return null;
  return (
    <section aria-label={name} className="mt-6 text-sm">
      <p className={textSecondaryOnSurface} id={wordsId}>
        {words(first.login)}
      </p>
      <ul className={`mt-2 space-y-1 ${pressClearanceStack}`}>
        {rows.map((row) => (
          <KeptRow key={row.id} row={row} rowRef={rowRef} writes={writes} />
        ))}
      </ul>
    </section>
  );
}

export function KeptWrites({ notKeptWordsId }: { readonly notKeptWordsId?: string }): ReactNode {
  const rowRef = useRowFocusKept();
  const rows = useWriteSelection("kept-while-signed-out", [EVERY_WRITE], keptWrites);
  return (
    <>
      <WriteList
        name="Changes not kept"
        rowRef={rowRef}
        rows={rows.filter((row) => !row.stored)}
        words={(login) =>
          `Leaving this page drops this. Check it after you sign in as ${login}, and do it again if needed:`
        }
        wordsId={notKeptWordsId}
      />
      <WriteList
        name="Kept changes"
        rowRef={rowRef}
        rows={rows.filter((row) => row.stored)}
        words={(login) => `Kept until you sign in again as ${login}:`}
      />
    </>
  );
}
