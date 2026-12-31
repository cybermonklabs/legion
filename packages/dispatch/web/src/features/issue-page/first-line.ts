import { drawnLine, firstLineOf } from "../refs/first-line";
import type { DispatchReferenceRoute } from "../refs/routes";
import { referenceTargetKind } from "../refs/target-id";
import { chipWords } from "./node-row-chip";

export {
  drawnLine,
  FIRST_LINE_LIMIT,
  firstLineOf,
  firstSentenceLength,
  LEADING_LABEL,
} from "../refs/first-line";

export function chipName(route: DispatchReferenceRoute | undefined, name: string): string {
  const block = route !== undefined && referenceTargetKind(route) === "block";
  return chipWords(block ? drawnLine(firstLineOf(name)) : name);
}
