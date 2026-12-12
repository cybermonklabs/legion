import type { components } from "@legion/contracts/dispatch-api";
import { createComment } from "../../api";

export const EXCHANGE_ENTRIES = 480;

/** Only the anonymous immediate-parent shape is kept; -1 denotes the one root. */
export const EXCHANGE_PARENTS = [
  -1, 0, 1, 1, 1, 4, 5, 1, 7, 8, 1, 10, 1, 12, 12, 13, 14, 12, 15, 17, 13, 20, 1, 20, 22, 23, 1, 26,
  19, 28, 28, 1, 31, 1, 33, 1, 35, 3, 1, 37, 38, 38, 39, 1, 1, 39, 5, 46, 1, 1, 1, 3, 1, 1, 40, 54,
  46, 1, 1, 9, 1, 19, 61, 1, 62, 64, 1, 66, 63, 1, 1, 1, 65, 72, 1, 1, 1, 1, 1, 1, 1, 1, 1, 82, 76,
  1, 1, 1, 1, 88, 1, 1, 1, 91, 1, 93, 1, 86, 1, 1, 1, 1, 100, 1, 1, 104, 15, 31, 106, 108, 1, 110,
  111, 112, 1, 112, 1, 1, 117, 1, 1, 1, 120, 122, 1, 1, 118, 125, 125, 118, 1, 1, 101, 126, 133,
  126, 135, 1, 129, 53, 139, 140, 1, 1, 143, 1, 1, 146, 140, 148, 1, 149, 150, 1, 149, 1, 1, 1, 1,
  1, 1, 1, 1, 1, 162, 163, 1, 1, 157, 1, 1, 1, 1, 171, 171, 174, 1, 1, 1, 1, 1, 180, 1, 182, 1, 184,
  178, 176, 177, 1, 189, 181, 191, 187, 177, 1, 1, 1, 1, 1, 1, 200, 196, 199, 1, 1, 1, 1, 206, 202,
  170, 1, 1, 1, 1, 1, 1, 1, 1, 166, 103, 1, 221, 1, 1, 1, 109, 171, 1, 227, 213, 211, 226, 221, 228,
  1, 1, 235, 198, 230, 1, 177, 240, 240, 1, 1, 1, 1, 1, 240, 1, 217, 1, 1, 1, 198, 1, 215, 1, 1,
  243, 1, 242, 247, 258, 1, 265, 265, 264, 268, 269, 1, 1, 1, 273, 244, 212, 168, 1, 278, 277, 271,
  280, 198, 1, 1, 228, 1, 280, 285, 287, 286, 288, 292, 293, 101, 293, 190, 297, 284, 290, 300, 1,
  179, 212, 280, 217, 302, 1, 308, 302, 309, 106, 312, 312, 314, 1, 305, 207, 284, 292, 320, 320,
  322, 205, 322, 325, 306, 240, 1, 214, 326, 331, 284, 1, 332, 177, 336, 1, 338, 1, 335, 153, 81, 1,
  344, 284, 1, 218, 188, 308, 350, 1, 261, 1, 224, 1, 1, 1, 130, 249, 170, 315, 1, 1, 1, 365, 351,
  367, 1, 369, 1, 371, 1, 373, 370, 375, 215, 284, 374, 379, 1, 381, 382, 382, 1, 380, 376, 386,
  387, 362, 385, 390, 378, 1, 233, 395, 1, 397, 378, 1, 0, 378, 1, 396, 1, 405, 378, 1, 1, 1, 1, 1,
  378, 1, 1, 1, 1, 1, 145, 1, 1, 213, 420, 423, 424, 1, 1, 425, 428, 0, 429, 431, 0, 1, 434, 1, 436,
  437, 1, 439, 354, 354, 1, 1, 444, 1, 1, 1, 1, 449, 448, 451, 1, 1, 177, 1, 370, 1, 31, 459, 250,
  460, 462, 463, 464, 1, 1, 442, 1, 57, 470, 469, 292, 106, 474, 1, 390, 477, 477,
] as const;

export async function seedLongExchange(key: string) {
  const parents = EXCHANGE_PARENTS.map((parent) => (parent === -1 ? null : parent));
  if (parents.length !== EXCHANGE_ENTRIES)
    throw new Error("exchange requires exactly 480 parent indexes");
  const entries: components["schemas"]["CommentWriteResponse"][] = [];
  for (const [index, parentIndex] of parents.entries()) {
    const parent = parentIndex === null ? undefined : entries[parentIndex];
    if (parentIndex !== null && (parentIndex >= index || parentIndex < 0 || parent === undefined)) {
      throw new Error(`exchange entry ${index} has no earlier immediate parent ${parentIndex}`);
    }
    entries.push(
      await createComment(key, {
        body: `Synthetic exchange entry ${String(index + 1).padStart(3, "0")}.`,
        ...(parent === undefined ? {} : { reply_to: parent.id }),
      })
    );
  }
  const boundaries = parents
    .map((_, parent) => {
      const children = entries.filter((_, index) => parents[index] === parent);
      return {
        first: children.slice(0, 50),
        parent: entries[parent]?.id,
        remaining: Math.max(0, children.length - 50),
      };
    })
    .filter((branch) => branch.first.length > 0);
  return { boundaries, entries, key, parents };
}
