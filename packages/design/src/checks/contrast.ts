import { CONTRAST_CHECKS } from "../theme/classes";
import { contrastRatio } from "../theme/contrast";
import { classModules, type DesignApp, type Finding } from "./design-app";

/** Load each app's registrations into the same registry the package's roles populate. */
export async function checkContrast(app: DesignApp): Promise<Finding[]> {
  await classModules(app);
  const findings: Finding[] = [];
  const minimum = app.minimums.contrast;
  console.log(`contrast: read ${CONTRAST_CHECKS.length} registered pairs in both schemes`);
  if (minimum !== undefined && CONTRAST_CHECKS.length < minimum)
    findings.push({
      file: app.stylesheet,
      message: `Expected at least ${minimum} registered contrast checks; read ${CONTRAST_CHECKS.length}.`,
    });
  for (const check of CONTRAST_CHECKS) {
    const ratios = {
      light: contrastRatio(check.foreground.light.oklch, check.background.light.oklch),
      dark: contrastRatio(check.foreground.dark.oklch, check.background.dark.oklch),
    };
    if (ratios.light >= check.minRatio && ratios.dark >= check.minRatio) continue;
    for (const scheme of ["light", "dark"] as const) {
      const ratio = ratios[scheme];
      findings.push({
        file: app.stylesheet,
        message: `${check.description}: ${scheme} contrast ${ratio} ${ratio < check.minRatio ? "is below" : "meets"} ${check.minRatio}`,
      });
    }
  }
  return findings;
}
