import { parseArgs } from "node:util";
import { checkClassesInBuildCss } from "@legion/design/checks/classes-in-build-css";
import { designApp } from "./design-app";

const { values } = parseArgs({ options: { built: { type: "string" } }, strict: true });
const findings = await checkClassesInBuildCss(
  values.built === undefined ? designApp : { ...designApp, builtDir: values.built }
);
for (const finding of findings) console.error(`${finding.file}: ${finding.message}`);
if (findings.length > 0) process.exitCode = 1;
