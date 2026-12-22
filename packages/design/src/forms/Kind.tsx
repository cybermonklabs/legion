import type { KindValue } from "./types";

const PATHS: Readonly<Record<string, string>> = {
  agent: "m8 1 2 5 5 2-5 2-2 5-2-5-5-2 5-2 2-5Z",
  issue: "M3 3h10v10H3V3Zm3 3h4M6 9h4",
  document: "M4 1.5h5l3 3v10H4v-13ZM9 2v3h3M6 8h4M6 11h4",
  image: "M2 2.5h12v11H2v-11Zm0 8 3.5-4L9 10l2-2 3 3M10.5 5h.1",
  file: "M4 1.5h5l3 3v10H4v-13ZM9 2v3h3",
  question: "M8 14a6 6 0 1 0 0-12 6 6 0 0 0 0 12ZM6 6a2 2 0 0 1 4 0c0 1.5-2 1.5-2 3M8 11v.1",
  approval: "m8 1.5 5 2V8c0 3-5 6.5-5 6.5S3 11 3 8V3.5l5-2Zm-2.5 6L7.5 10 11 6",
  ask: "M3 2.5h10v8H8l-4 3v-3H3v-8ZM6 5.5h4M6 8h2",
  comment: "M2 3h12v8H7l-4 3v-3H2V3Z",
  message: "M1.5 3h13v10h-13V3Zm0 0L8 8l6.5-5",
  decision: "m8 1 6 7-6 7-6-7 6-7Zm-2.5 7 2 2 3.5-4",
  statement: "M3 2h10v12H3V2Zm3 3h4M6 8h4M6 11h2",
  requirement: "M3 2h10v12H3V2Zm2 6 2 2 4-4",
  check: "M2 2h12v12H2V2Zm3 6 2 2 4-4",
  step: "M2 12h4V8h4V4h4M11 4h3v3",
  thread: "M2 2h9v6H6l-3 2V8H2V2Zm5 9h3l3 3v-3h1V6",
  component: "m8 1 6 3.5v7L8 15l-6-3.5v-7L8 1ZM2 4.5 8 8l6-3.5M8 8v7",
};

export interface KindProps {
  readonly value: KindValue;
  readonly className?: string;
  readonly markOnly?: boolean;
}

/** A kind stays neutral, independently of the item's state. */
export function Kind({ value, className, markOnly = false }: KindProps) {
  const known = Object.hasOwn(PATHS, value.kind);
  return (
    <span className={`inline-flex items-center gap-1 ${className ?? ""}`}>
      <svg
        aria-hidden="true"
        data-kind-mark={known ? value.kind : "unknown"}
        className="size-4 shrink-0 text-text-muted"
        viewBox="0 0 16 16"
        fill="none"
        stroke="currentColor"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      >
        <path d={known ? PATHS[value.kind] : "M3 2h10v12H3V2Zm3 4h4M6 9h4"} />
      </svg>
      {markOnly ? null : (
        <span {...value.dataAttributes} className="text-xs font-semibold text-text-muted">
          {value.word}
        </span>
      )}
    </span>
  );
}
