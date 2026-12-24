// A planted pull request adds this file and planted-b.ts, and is closed without a merge. The two
// import each other (a dependency-cruiser cycle), nothing imports either (Knip: unused files),
// and `values[0]` is `number | undefined` under noUncheckedIndexedAccess (tsc: TS2322).
// biome-ignore lint/suspicious/noImportCycles: the cycle is the planted dependency-cruiser finding
import { second } from "./planted-b";

const values: number[] = [second];
export const first: number = values[0];
