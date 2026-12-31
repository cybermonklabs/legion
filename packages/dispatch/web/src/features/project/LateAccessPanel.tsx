import { type ComponentProps, type ReactNode, useEffect, useState } from "react";

import { QueryError } from "../../components/QueryError";
import { loadAccessPanel, useAccessPanel } from "./access-panel-store";
import type { ProjectAccessPanel } from "./ProjectAccessPanel";

export function LateAccessPanel(props: ComponentProps<typeof ProjectAccessPanel>): ReactNode {
  const parts = useAccessPanel();
  const [load, setLoad] = useState<"first" | "failed" | "again">("first");
  useEffect(() => {
    if (parts !== undefined || load === "failed") return;
    let drawn = true;
    loadAccessPanel().catch(() => {
      if (drawn) setLoad("failed");
    });
    return () => {
      drawn = false;
    };
  }, [load, parts]);
  if (parts !== undefined) {
    const { ProjectAccessPanel } = parts;
    return <ProjectAccessPanel {...props} />;
  }
  if (load === "first") return <p role="status">Loading project access…</p>;
  return (
    <QueryError
      message="Could not load project access."
      onRetry={() => setLoad("again")}
      retrying={load === "again"}
    />
  );
}
