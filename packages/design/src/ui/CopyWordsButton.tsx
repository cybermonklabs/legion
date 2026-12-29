import { PressButton } from "./Button";
import { CopyNote, useCopy } from "./copy";
import { Icon } from "./Icon";
import { useTooltipsOn } from "./TooltipsOff";

export interface CopyWordsButtonProps {
  readonly label: string;
  readonly marks?: Readonly<Record<`data-${string}`, string>>;
  readonly text: string;
  readonly words: string;
}

export function CopyWordsButton({ label, marks, text, words }: CopyWordsButtonProps) {
  const { copy, status } = useCopy(text);
  const tooltips = useTooltipsOn();
  const failed = status === "failed";
  return (
    <span className="relative inline-flex min-w-0 max-w-full flex-wrap items-center gap-1">
      <PressButton
        aria-label={label}
        onClick={copy}
        pending={status === "pending"}
        square={false}
        title={tooltips ? label : undefined}
        variant="ghost"
        wrap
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
        <code className="min-w-0 font-mono text-xs wrap-anywhere select-all">{text}</code>
      ) : null}
    </span>
  );
}
