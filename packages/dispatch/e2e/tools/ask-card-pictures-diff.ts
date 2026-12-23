import { readFileSync } from "node:fs";
import { join } from "node:path";

import { PICTURES } from "../ask-card-fixtures";
import { comparePictures } from "../ask-card-pictures-diff";

const [built, demo, out] = process.argv.slice(2);
if (built === undefined || demo === undefined || out === undefined) {
  throw new Error("name the build's pictures, the demo's and where to write: <built> <demo> <out>");
}
comparePictures(PICTURES, built, demo, out);
console.log(readFileSync(join(out, "report.md"), "utf8"));
