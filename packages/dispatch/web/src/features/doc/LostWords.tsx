import { Button, DisclosureButton, IconButton } from "@legion/design/ui";
import {
  answerLostWords,
  lostWordsOf,
  onLostWords,
  type PutBack,
  type LostWords as Words,
} from "@legion/proof-editor/lost-words";
import {
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { useTooltips } from "../../components/tooltips";
import { useCopyFeedback } from "../../hooks/useCopyFeedback";
import { pagePaperBg, textPrimaryOnSurface } from "../../theme/classes";
import { dangerText, pageInkText, surfaceBg } from "../../theme/shell-classes";

const REMOVED = "Your words were removed:";
const WORDS_WITHOUT_A_WIDTH = 8;

function closedLine(text: string, words: number): string {
  const all = text.split(/\s+/u);
  return `${REMOVED} “${all.slice(0, words).join(" ")}${words < all.length ? "…" : ""}”`;
}

function WordsThatFit({ text }: { readonly text: string }): ReactNode {
  const line = useRef<HTMLSpanElement>(null);
  const [words, setWords] = useState(WORDS_WITHOUT_A_WIDTH);
  useLayoutEffect(() => {
    const shown = line.current;
    const room = shown?.parentElement?.parentElement;
    if (shown === null || room === null || room === undefined) return;
    const fit = () => {
      const width = room.getBoundingClientRect().right - shown.getBoundingClientRect().left;
      if (width <= 0) return;
      const probe = shown.cloneNode() as HTMLElement;
      probe.style.position = "absolute";
      probe.style.visibility = "hidden";
      room.append(probe);
      let fitting = 0;
      let over = text.split(/\s+/u).length + 1;
      while (over - fitting > 1) {
        const tried = Math.floor((fitting + over) / 2);
        probe.textContent = closedLine(text, tried);
        if (probe.getBoundingClientRect().width <= width) fitting = tried;
        else over = tried;
      }
      probe.remove();
      setWords(Math.max(1, fitting));
    };
    fit();
    const watch = new ResizeObserver(fit);
    watch.observe(room);
    return () => watch.disconnect();
  }, [text]);
  return (
    <span className="whitespace-nowrap" ref={line}>
      {closedLine(text, words)}
    </span>
  );
}

interface Answers {
  readonly onDismiss: (words: Words) => void;
  readonly onPutBack: ((words: Words) => void) | undefined;
}

function Actions({
  copy,
  copied,
  onDismiss,
  onPutBack,
  words,
}: Answers & {
  readonly copied: boolean;
  readonly copy: () => void;
  readonly words: Words;
}): ReactNode {
  return (
    <div className="flex w-full shrink-0 items-center gap-2 max-sm:*:last:ml-auto sm:w-auto">
      <Button onClick={copy} variant="secondary-compact">
        {copied ? "Copied" : "Copy"}
      </Button>
      {onPutBack === undefined ? null : (
        <Button onClick={() => onPutBack(words)} variant="secondary-compact">
          Put back
        </Button>
      )}
      <IconButton icon="close" label="Dismiss" onClick={() => onDismiss(words)} />
    </div>
  );
}

const ROW = "flex flex-wrap items-center gap-x-3";
const FULL_TEXT = "whitespace-pre-wrap break-words";
const NOT_COPIED = "This text could not be copied: select it above and copy it yourself.";

function OnePiece({ words, ...answers }: Answers & { readonly words: Words }): ReactNode {
  const { text } = words;
  const [opened, setOpened] = useState(false);
  const { copy, status } = useCopyFeedback();
  const failed = typeof status === "object";
  const open = opened || failed;
  return (
    <div className={ROW}>
      <div className="min-w-0 max-sm:basis-full sm:flex-1">
        <DisclosureButton onClick={() => setOpened(!open)} open={open} size="page">
          {open ? REMOVED : <WordsThatFit text={text} />}
        </DisclosureButton>
      </div>
      {open ? <p className={`basis-full pb-1.5 pl-5 sm:order-1 ${FULL_TEXT}`}>{text}</p> : null}
      {failed ? <p className={`basis-full pl-5 sm:order-1 ${dangerText}`}>{NOT_COPIED}</p> : null}
      <Actions
        {...answers}
        copied={status === "copied"}
        copy={() => copy(text)}
        words={words}
      />
    </div>
  );
}

function ListedPiece({ words, ...answers }: Answers & { readonly words: Words }): ReactNode {
  const { copy, status } = useCopyFeedback();
  return (
    <li className={`${ROW} py-1`}>
      <p className={`min-w-0 max-sm:basis-full sm:flex-1 ${FULL_TEXT}`}>{words.text}</p>
      <Actions
        {...answers}
        copied={status === "copied"}
        copy={() => copy(words.text)}
        words={words}
      />
      {typeof status === "object" ? <p className={`basis-full ${dangerText}`}>{NOT_COPIED}</p> : null}
    </li>
  );
}

function SeveralPieces({
  entries,
  ...answers
}: Answers & { readonly entries: readonly Words[] }): ReactNode {
  const [open, setOpen] = useState(false);
  return (
    <>
      <DisclosureButton onClick={() => setOpen(!open)} open={open} size="page">
        {entries.length} pieces of your text were removed
      </DisclosureButton>
      {open ? (
        <ul className="pb-1 pl-5">
          {entries.map((words) => (
            <ListedPiece {...answers} key={words.key} words={words} />
          ))}
        </ul>
      ) : null}
    </>
  );
}

function firstLine(entries: readonly Words[]): string {
  const [first] = entries;
  if (first === undefined) return "";
  return entries.length === 1
    ? closedLine(first.text, WORDS_WITHOUT_A_WIDTH)
    : `${entries.length} pieces of your text were removed`;
}

export function LostWords({
  artifactId,
  login,
  putBack,
}: {
  readonly artifactId: string;
  readonly login: string;
  readonly putBack: ((words: Words) => PutBack | undefined) | undefined;
}): ReactNode {
  const tooltips = useTooltips();
  const entries = useSyncExternalStore(
    onLostWords,
    useCallback(() => lostWordsOf(artifactId, login), [artifactId, login])
  );
  const [announced, setAnnounced] = useState("");
  const latest = useRef(entries);
  latest.current = entries;
  const any = entries.length > 0;
  useEffect(() => setAnnounced(any ? firstLine(latest.current) : ""), [any]);
  const [only] = entries;
  const answers: Answers = {
    onDismiss: ({ key }) => answerLostWords(artifactId, key),
    onPutBack:
      putBack === undefined
        ? undefined
        : (words) => {
            const done = putBack(words);
            if (done !== undefined) answerLostWords(artifactId, words.key, done);
          },
  };
  return (
    <>
      <p className="sr-only" role="status">
        {announced}
      </p>
      {only === undefined ? null : (
        <section
          aria-label="Your words that were removed"
          className={`sticky top-[var(--document-line-top,max(var(--issue-identity-height,0px),var(--issue-view-row-height,0px)))] z-(--layer-document-line) max-h-[50vh] overflow-y-auto py-1 text-sm ${tooltips ? `${surfaceBg} ${textPrimaryOnSurface}` : `${pagePaperBg} ${pageInkText}`}`}
        >
          {entries.length === 1 ? (
            <OnePiece {...answers} key={only.key} words={only} />
          ) : (
            <SeveralPieces {...answers} entries={entries} />
          )}
        </section>
      )}
    </>
  );
}
