import { PressButton } from "./Button";
import { CopyResult, useCopy } from "./copy";
import { Icon } from "./Icon";

export interface CopyWordsButtonProps {
  readonly label: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
  readonly text: string;
  readonly words: string;
}

export function CopyWordsButton({ label, marks, text, words }: CopyWordsButtonProps) {
  const { copy, failedText, pending, status } = useCopy();
  return (
    <span className="relative inline-flex min-w-0 max-w-full flex-wrap items-center gap-1">
      <PressButton
        aria-label={label}
        onClick={(event) => copy(text, event.currentTarget)}
        pending={pending}
        square={false}
        title={label}
        variant="ghost"
        wrap="over-a-note"
      >
        <Icon name="copy" />
        <span {...marks} className="relative select-text">
          {words}
        </span>
      </PressButton>
      <CopyResult
        className={
          status === "failed"
            ? "min-w-0 wrap-anywhere"
            : "pointer-events-none absolute end-0 top-[calc(100%-0.5rem)] z-10 rounded-sm bg-surface px-1 leading-none md:top-[calc(100%-0.25rem)]"
        }
        failedText={failedText}
        status={status}
      />
    </span>
  );
}
