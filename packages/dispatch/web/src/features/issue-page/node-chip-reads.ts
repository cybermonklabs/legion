import { useMemo } from "react";

import { useAgentText } from "../refs/AgentName";
import { usePlainHeadline } from "../refs/plain-text";
import { citedPostName, citesPost } from "../refs/post-citation";
import { deletedLineText, postDeletion } from "../refs/post-marks";
import { namesBlockByLine, useKnownReferences } from "../refs/reference-names";
import { parseNodeReference } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { chipName } from "./first-line";
import type { NodeChip } from "./issue-tree";
import { chipWords, documentWord } from "./node-row-chip";
import { titleReading } from "./statement-rules";

/** The chip's own naming rule, including citation/deletion actors and role lookups. */
export function useNodeChipRead(chip: NodeChip, issue: string | undefined) {
  const ambiguous = chip.ambiguous === true;
  const gone = chip.gone && !ambiguous;
  const target = parseNodeReference(chip.ref);
  const { cited, lines } = useKnownReferences();
  const blockLine = !ambiguous && !gone && namesBlockByLine(target, chip.reading);
  const line = blockLine ? lines.get(chip.ref) : undefined;
  const { author } = useAgentText(chip, cited.get(chip.ref), ambiguous, gone, blockLine);
  const actors = { author, label: author };
  const deleted = postDeletion({ deleted_at: chip.deletedAt, deleted_by: chip.deletedBy });
  const citation =
    ambiguous ||
    gone ||
    blockLine ||
    chip.reading === undefined ||
    target === undefined ||
    !citesPost(target)
      ? undefined
      : citedPostName(target, cited.get(chip.ref), actors);
  // A document its delete marked is drawn by its deleted line in place of the page's word for it,
  // which says why it opens no text, and which no citation goes before, since a document has none.
  const anyDocument = ambiguous ? undefined : documentWord(target, issue);
  const deletedDocument =
    anyDocument !== undefined &&
    citation === undefined &&
    !gone &&
    deleted !== null &&
    chip.reading !== undefined;
  const word =
    anyDocument === undefined || deletedDocument
      ? undefined
      : (chip.reading?.chipWord ?? anyDocument);
  const deletedLine =
    deleted === null || (citation === undefined && !deletedDocument)
      ? undefined
      : chipWords(deletedLineText(deleted, actors));
  const address = useMemo(() => titleReading(chip.ref), [chip.ref]);
  const { reads, text } = usePlainHeadline(
    ambiguous ||
      gone ||
      word !== undefined ||
      blockLine ||
      citation !== undefined ||
      deletedLine !== undefined
      ? undefined
      : address,
    undefined,
    { issue, surface: "node-row-chip", taskComments: WHOLE_TEXT }
  );
  const named = text !== undefined && text.named.length > 0;
  const name =
    citation !== undefined
      ? chipWords(citation)
      : deletedLine !== undefined
        ? deletedLine
        : line !== undefined
          ? chipName(target, line)
          : text !== undefined && named
            ? chipName(target, text.text)
            : "";
  const words = ambiguous ? chip.ref : (word ?? name);
  return {
    ambiguous,
    deleted,
    deletedDocument,
    deletedLine,
    gone,
    name,
    reads,
    target,
    word,
    words,
  };
}
