import { PressButton } from "./Button";
import { CopyNote, useCopy } from "./copy";
import { Icon } from "./Icon";

export interface CopyWordsButtonProps {
  readonly label: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
  readonly text: string;
  readonly words: string;
}

export function CopyWordsButton({ label, marks, text, words }: CopyWordsButtonProps) {
  const { copy, failedText, status } = useCopy(text);
  const failed = status === "failed";
  return (
    <span
      className={`relative inline-flex max-w-full flex-wrap items-center gap-1${failed ? "" : " shrink-0"}`}
    >
      <PressButton
        aria-label={label}
        onClick={copy}
        pending={status === "pending"}
        square={false}
        title={label}
        variant="ghost"
        wrap="narrow-sides"
      >
        <Icon name="copy" />
        <span {...marks} className="relative select-text">
          {words}
        </span>
      </PressButton>
      <CopyNote
        className={
          failed
            ? ""
            : "pointer-events-none absolute end-0 top-full z-10 rounded-sm bg-surface px-1"
        }
        status={status}
      />
      {failed ? (
        <code className="min-w-0 font-mono text-xs wrap-anywhere select-all">{failedText}</code>
      ) : null}
    </span>
  );
}
