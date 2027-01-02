import { type ReactNode, useMemo } from "react";
import { editedName } from "../refs/post-marks";
import { type KnownReferences, useKnownReferences } from "../refs/reference-names";
import { readTextReferences } from "../refs/text-references";

function namedWords(
  text: string,
  { deleted, edited, names }: Pick<KnownReferences, "deleted" | "edited" | "names">
): string {
  if (names.size === 0 || !text.includes("://")) return text;
  let words = "";
  let from = 0;
  for (const found of readTextReferences(text).references) {
    const { reference } = found;
    const name = reference === undefined ? undefined : names.get(reference);
    if (reference === undefined || name === undefined) continue;
    if (found.form !== "address" || found.inCode || found.start < from) continue;
    if (text.slice(found.start - 2, found.start) === "](") continue;
    const angled = text[found.start - 1] === "<" && text[found.end] === ">";
    const start = angled ? found.start - 1 : found.start;
    const marked = edited.has(reference) && !deleted.has(reference);
    words += text.slice(from, start) + editedName(name, marked);
    from = angled ? found.end + 1 : found.end;
  }
  return from === 0 ? text : words + text.slice(from);
}

export function TreeFarWords({ text }: { readonly text: string }): ReactNode {
  const { deleted, edited, names } = useKnownReferences();
  const words = useMemo(
    () => namedWords(text, { deleted, edited, names }),
    [deleted, edited, names, text]
  );
  return <span className="whitespace-pre-wrap">{words}</span>;
}
