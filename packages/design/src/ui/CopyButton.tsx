import { CopyNote, useCopy } from "./copy";
import { IconButton } from "./IconButton";
import { Tooltip } from "./Tooltip";

export interface CopyButtonProps {
  readonly label: string;
  readonly text: string;
}

export function CopyButton({ label, text }: CopyButtonProps) {
  const { copy, status } = useCopy(text);
  return (
    <span className="relative inline-flex shrink-0 items-center">
      <Tooltip label={label}>
        <IconButton icon="copy" label={label} onClick={copy} pending={status === "pending"} />
      </Tooltip>
      <CopyNote className="pointer-events-none absolute end-0 top-full" status={status} />
    </span>
  );
}
