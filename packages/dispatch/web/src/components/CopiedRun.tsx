import type { ReactNode } from "react";
import { CopyButton } from "./CopyButton";

export const COPY_THE_COMMAND = "Copy the command";

export function CopiedRun({ run }: { readonly run: string }): ReactNode {
  return (
    <span className="inline-flex max-w-full min-w-0 items-center gap-1 align-top">
      <code className="min-w-0 break-all">{run}</code>
      <CopyButton label={COPY_THE_COMMAND} value={run} what="command" />
    </span>
  );
}
