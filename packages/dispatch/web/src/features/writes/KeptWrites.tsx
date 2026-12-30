import { Button } from "@legion/design/ui";
import { type ReactNode, type RefCallback, useCallback, useLayoutEffect, useRef } from "react";

import { focusableIn, focusNoScroll } from "../../components/focus-place";
import {
  dangerText,
  pressClearance,
  pressClearanceStack,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { discardWrite } from "./discard-write";
import { endedWithoutVerdict, SendInterruptedError } from "./keyed-write";
import { EVERY_WRITE } from "./write-groups";
import { useWriteSelection, useWrites, type Write } from "./write-store";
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

function useRowFocusKept(): RefCallback<HTMLElement> {
  const left = useRef<{ readonly id: string; readonly near: readonly HTMLElement[] } | null>(null);
  useLayoutEffect(() => {
    if (left.current === null) return;
    const { id, near } = left.current;
    left.current = null;
    const next =
      document.querySelector<HTMLElement>(`[data-kept-write="${id}"] button`) ??
      near.find((control) => control.isConnected);
    if (next !== undefined) focusNoScroll(next);
  });
  return useCallback((row: HTMLElement | null) => {
    const id = row?.dataset.keptWrite;
    if (row === null || id === undefined) return undefined;
    return () => {
      const { activeElement } = document;
      if (!row.contains(activeElement) || !activeElement?.matches(":focus-visible")) return;
      left.current = { id, near: controlsNearestFirst(row) };
    };
  }, []);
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
          <li
            className={`flex min-h-8 flex-wrap items-center gap-x-2 gap-y-1 ${pressClearance}`}
            data-kept-write={row.id}
            key={row.id}
            ref={rowRef}
          >
            {row.status === "refused" ? (
              <>
                <span className={`min-w-0 flex-1 ${dangerText}`}>
                  {endedWithoutVerdict(row.refusal) &&
                  !(row.refusal instanceof SendInterruptedError)
                    ? notConfirmedRowText(row.label, row.made)
                    : `${row.label} — Not saved`}
                </span>
                <Button onClick={() => discardWrite(writes, row)} variant="secondary-compact">
                  {DISCARD_LABEL}
                </Button>
              </>
            ) : (
              <span className="min-w-0 flex-1">{row.label}</span>
            )}
          </li>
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
