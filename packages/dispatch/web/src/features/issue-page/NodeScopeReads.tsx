import { Fragment, type ReactNode } from "react";

import { AgentNameReads } from "../refs/agent-name-reads";
import { MarkdownBodyNames } from "../refs/MarkdownBody";
import { postDeletion } from "../refs/post-marks";
import { WHOLE_TEXT } from "../refs/task-comments";
import type { NodeChip, TreeNode } from "./issue-tree";
import { useNodeChipRead } from "./node-chip-reads";
import { useNodeLine } from "./node-line-reads";
import { RowTextReads } from "./row-text-reads";

function LineReads({ node }: { readonly node: Parameters<typeof useNodeLine>[0] }): ReactNode {
  return useNodeLine(node, { surface: "node-row-first-line" }).reads;
}

function ParentLineReads({
  node,
}: {
  readonly node: Parameters<typeof useNodeLine>[0];
}): ReactNode {
  return useNodeLine(node, { surface: "node-row-parent-line" }).reads;
}

/** The text and facts one NodeRow selects, without its layout, controls or editor. */
export function NodeScopeReads({
  body,
  editing = false,
  node,
  oneLine,
}: {
  readonly body: boolean;
  readonly editing?: boolean;
  readonly node: TreeNode;
  readonly oneLine: boolean;
}): ReactNode {
  const deleted = postDeletion({ deleted_at: node.deletedAt, deleted_by: node.deletedBy });
  const parent = node.parentLine;
  const parentDeleted =
    parent === undefined
      ? null
      : postDeletion({ deleted_at: parent.deletedAt, deleted_by: parent.deletedBy });
  return (
    <>
      <AgentNameReads
        actors={[
          node.keptBy,
          node.child?.claim?.actor,
          deleted?.by ?? undefined,
          parentDeleted?.by ?? undefined,
        ]}
      />
      {deleted !== null || editing ? null : oneLine ? (
        <LineReads node={node} />
      ) : node.child === undefined ? (
        <RowTextReads markdown={node.text} source={node.source} tree={node.tree} />
      ) : null}
      {oneLine ? null : (
        <>
          {(node.options ?? []).map((option) => (
            <Fragment key={option.label}>
              <MarkdownBodyNames
                markdown={option.label}
                source={node.source}
                taskComments={WHOLE_TEXT}
                tree={option.labelTree}
                variant="inline"
                wholeText
              />
              {body && option.description !== undefined ? (
                <MarkdownBodyNames
                  markdown={option.description}
                  source={node.source}
                  taskComments={WHOLE_TEXT}
                  tree={option.descriptionTree}
                  variant="inline"
                  wholeText
                />
              ) : null}
            </Fragment>
          ))}
          {node.answer === undefined ? null : (
            <>
              {node.answer.text === "" ? null : (
                <RowTextReads
                  markdown={node.answer.text}
                  source={node.source}
                  tree={node.answer.textTree}
                />
              )}
              {node.options !== undefined
                ? null
                : node.answer.selected.map((option, index) => (
                    <MarkdownBodyNames
                      key={option}
                      markdown={option}
                      source={node.source}
                      taskComments={WHOLE_TEXT}
                      tree={node.answer?.selectedTrees?.[index]}
                      variant="inline"
                      wholeText
                    />
                  ))}
            </>
          )}
          {node.alsoUnder.map((chip) => (
            <ChipReads chip={chip} issue={node.source?.issue} key={`also:${chip.ref}`} />
          ))}
          {node.chips.map((chip) => (
            <ChipReads chip={chip} issue={node.source?.issue} key={chip.ref} />
          ))}
        </>
      )}
      {parent === undefined || parentDeleted !== null ? null : <ParentLineReads node={parent} />}
    </>
  );
}

function ChipReads({
  chip,
  issue,
}: {
  readonly chip: NodeChip;
  readonly issue: string | undefined;
}): ReactNode {
  return useNodeChipRead(chip, issue).reads;
}
