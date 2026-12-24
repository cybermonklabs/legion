import { type ReactNode, useRef } from "react";

import { useFootInset } from "../../../hooks/useFootInset";

export function BroadcastFoot({ children }: { children: ReactNode }): ReactNode {
  const footRef = useRef<HTMLDivElement>(null);
  useFootInset(footRef, true, "page");
  return (
    <div className="sticky bottom-0 z-10 mt-3 space-y-2 narrow-or-short:contents" ref={footRef}>
      {children}
    </div>
  );
}
