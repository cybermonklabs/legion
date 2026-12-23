import { type ReactNode, useEffect } from "react";

import { useInboxWrites } from "./ask-writes";
import { AskSnoozeContext, AskSnoozeWritesProvider } from "./useAskSnooze";

export function SnoozeWrites({
  children,
  onOut,
}: {
  children: ReactNode;
  onOut?: (out: ReadonlySet<string>) => void;
}): ReactNode {
  return (
    <AskSnoozeWritesProvider>
      {children}
      {onOut === undefined ? null : <ReportOut onOut={onOut} />}
    </AskSnoozeWritesProvider>
  );
}

function ReportOut({ onOut }: { onOut: (out: ReadonlySet<string>) => void }): ReactNode {
  const { out } = useInboxWrites(AskSnoozeContext);
  useEffect(() => {
    onOut(out);
  }, [onOut, out]);
  return null;
}
