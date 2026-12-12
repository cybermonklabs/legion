import { checkClassesInBuildCss } from "@legion/design/checks/classes-in-build-css";
import { designApp } from "./design-app";

const findings = await checkClassesInBuildCss(designApp);
for (const finding of findings) console.error(`${finding.file}: ${finding.message}`);
if (findings.length > 0) process.exitCode = 1;
