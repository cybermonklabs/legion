export interface HumanEditHeadFields {
  readonly name?: string | undefined;
  readonly from_version?: number | undefined;
  readonly to_version?: number | undefined;
  readonly editors?: readonly string[] | undefined;
}

export function humanEditHead(edit: HumanEditHeadFields): string {
  const editors = edit.editors ?? [];
  const by = editors.length === 0 ? "" : `, edited by ${editors.join(", ")}`;
  return `${edit.name ?? "document"} v${edit.from_version ?? "?"} to v${edit.to_version ?? "?"}${by}`;
}

export const HUMAN_EDIT_DIFF_CUT_NOTE = "(diff cut at 4,096 bytes)";

export const HUMAN_EDIT_DIFF_MAX = 4096;

export function fenceFor(text: string): string {
  let longest = 2;
  for (const [run] of text.matchAll(/`+/g)) longest = Math.max(longest, run.length);
  return "`".repeat(longest + 1);
}

export function humanEditDiffBlock(diff: string | undefined, cut: boolean | undefined): string {
  if (diff === undefined || diff === "") return cut === true ? HUMAN_EDIT_DIFF_CUT_NOTE : "";
  const bytes = new TextEncoder();
  let shown = diff;
  let note = cut === true;
  if (bytes.encode(shown).length > HUMAN_EDIT_DIFF_MAX) {
    let kept = "";
    let size = 0;
    for (const line of shown.split("\n").slice(0, -1)) {
      size += bytes.encode(`${line}\n`).length;
      if (size > HUMAN_EDIT_DIFF_MAX) break;
      kept += `${line}\n`;
    }
    shown = kept;
    note = true;
  }
  if (shown === "") return HUMAN_EDIT_DIFF_CUT_NOTE;
  const fence = fenceFor(shown);
  const body = shown.endsWith("\n") ? shown : `${shown}\n`;
  return `${fence}diff\n${body}${fence}${note ? `\n${HUMAN_EDIT_DIFF_CUT_NOTE}` : ""}`;
}
