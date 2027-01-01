import { PressButton } from "./Button";
import { CopyNote, useCopy } from "./copy";
import { Icon } from "./Icon";

export interface CopyWordsButtonProps {
  readonly label: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
  readonly role?: "menuitem";
  readonly text: string;
  readonly words: string;
}

export function CopyWordsButton({ label, marks, role, text, words }: CopyWordsButtonProps) {
  const { copy, failedText, status } = useCopy(text);
  const failed = status === "failed";
  return (
    <span className="relative inline-flex min-w-0 max-w-full flex-wrap items-center gap-1">
      <PressButton
        aria-label={label}
        onClick={copy}
        pending={status === "pending"}
        role={role}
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
      <CopyNote
        className={
          failed
            ? ""
            : "pointer-events-none absolute end-0 top-[calc(100%-0.5rem)] z-10 rounded-sm bg-surface px-1 leading-none md:top-[calc(100%-0.25rem)]"
        }
        status={status}
      />
      {failed ? (
        <code className="min-w-0 font-mono text-xs wrap-anywhere select-all">{failedText}</code>
      ) : null}
    </span>
  );
}
