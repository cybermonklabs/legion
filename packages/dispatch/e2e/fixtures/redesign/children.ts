import { createIssue, patchIssue } from "../../api";

export const DIRECT_CHILDREN = 82;
export const CHILD_PAGE_SIZE = 20;

/** 82 direct children and seven deeper descendants; direct and whole-tree totals differ. */
export async function seedChildren(key: string, project: string) {
  const direct = [];
  const descendants = [];
  for (let index = 0; index < DIRECT_CHILDREN; index += 1) {
    const child = await createIssue({
      force: true,
      parent: key,
      project,
      title: `Cedar child ${index + 1}`,
    });
    if (index < 55) await patchIssue(child.key, { status: "done" });
    direct.push(child);
  }
  const parent = direct[0];
  if (parent === undefined) throw new Error("child shape has no parent for descendants");
  for (let index = 0; index < 7; index += 1) {
    const child = await createIssue({
      force: true,
      parent: parent.key,
      project,
      title: `Fern descendant ${index + 1}`,
    });
    await patchIssue(child.key, { status: "done" });
    descendants.push(child);
  }
  return {
    descendants,
    direct,
    first: direct.slice(0, CHILD_PAGE_SIZE),
    key,
    progress: { directDone: 55, directTotal: 82, subtreeDone: 62, subtreeTotal: 89 },
    remaining: DIRECT_CHILDREN - CHILD_PAGE_SIZE,
  };
}
