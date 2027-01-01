import type { ReactNode } from "react";

import { useTooltips } from "../../components/tooltips";
import { REF_PICKER_KIND_NAMES, type RefPickerRow } from "./ref-picker";

export function RefKindIcon({ kind }: { kind: RefPickerRow["kind"] }): ReactNode {
  const tooltips = useTooltips();
  return (
    <svg
      aria-hidden="true"
      className="size-4 shrink-0"
      fill="none"
      stroke="currentColor"
      strokeLinecap="round"
      strokeLinejoin="round"
      strokeWidth={1.75}
      viewBox="0 0 24 24"
    >
      {tooltips ? <title>{kind === "date" ? "Date" : REF_PICKER_KIND_NAMES[kind]}</title> : null}
      {kindShapes(kind)}
    </svg>
  );
}

function kindShapes(kind: RefPickerRow["kind"]): ReactNode {
  if (kind === "date") {
    return (
      <>
        <rect height="15" rx="2" width="17" x="3.5" y="5.5" />
        <path d="M7.5 3.5v4M16.5 3.5v4M3.5 10h17" />
      </>
    );
  }
  if (kind === "issue") {
    return (
      <>
        <circle cx="12" cy="12" r="8" />
        <path d="M12 8v4l2.5 2" />
      </>
    );
  }
  if (kind === "document") {
    return (
      <>
        <path d="M7 3h7l3 3v15H7z" />
        <path d="M14 3v4h4M10 12h4M10 16h4" />
      </>
    );
  }
  if (kind === "comment") {
    return (
      <>
        <path d="M5 6.5h14v10H9l-4 3z" />
        <path d="M9 10h6M9 13h4" />
      </>
    );
  }
  if (kind === "ask") {
    return (
      <>
        <circle cx="12" cy="12" r="8" />
        <path d="M9.8 9.5a2.3 2.3 0 1 1 3.3 2.1c-.9.5-1.1.9-1.1 1.9M12 16h.01" />
      </>
    );
  }
  if (kind === "message") {
    return (
      <>
        <path d="M5 6.5h14v10H9l-4 3z" />
        <path d="M9 10h6M9 13h6" />
      </>
    );
  }
  if (kind === "person") {
    return (
      <>
        <circle cx="12" cy="8" r="3.5" />
        <path d="M5.5 20a6.5 6.5 0 0 1 13 0" />
      </>
    );
  }
  if (kind === "agent") {
    return (
      <>
        <rect height="11" rx="2.5" width="16" x="4" y="7" />
        <path d="M9.5 11.5h.01M14.5 11.5h.01M9.5 15h5M12 7V4" />
      </>
    );
  }
  if (kind === "role") {
    return (
      <>
        <path d="M12 3.5 19 6v6c0 4-3 7-7 8.5C8 19 5 16 5 12V6z" />
        <path d="M9.5 12l1.8 1.8 3.2-3.6" />
      </>
    );
  }
  if (kind === "component") {
    return (
      <>
        <path d="M12 3.5 19.5 8v8L12 20.5 4.5 16V8z" />
        <path d="M4.5 8 12 12.2 19.5 8M12 12.2v8.3" />
      </>
    );
  }
  if (kind === "requirement") {
    return (
      <>
        <rect height="14" rx="2.5" width="14" x="5" y="5" />
        <path d="M8.5 10h7M8.5 14h4" />
      </>
    );
  }
  if (kind === "check") {
    return <path d="M4.5 12.5 9 17 19.5 6" />;
  }
  return <path d="M6 4v16M9 7.5h9M9 12h9M9 16.5h5" />;
}
