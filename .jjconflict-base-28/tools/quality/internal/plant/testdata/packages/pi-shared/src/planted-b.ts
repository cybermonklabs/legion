// The other half of the planted cycle; planted-a.ts says why the two exist.
// biome-ignore lint/suspicious/noImportCycles: the cycle is the planted dependency-cruiser finding
import { first } from "./planted-a";

export const second: number = first + 1;
