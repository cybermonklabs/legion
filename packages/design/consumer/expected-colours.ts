// Values from Dispatch's built-theme-light.css and built-theme-dark.css fixtures. The keys are
// package roles; each pair is light, dark. The source tokens are recorded beside each pair.
export const EXPECTED_COLOURS: Readonly<Record<string, readonly [string, string]>> = {
  bg: ["oklch(98.4% .003 247.858)", "oklch(12.9% .042 264.695)"], // canvas
  surface: ["#fff", "oklch(20.8% .042 265.755)"], // surface
  "surface-hover": ["oklch(96.8% .007 247.896)", "oklch(27.9% .041 260.031)"], // surface-muted
  border: ["oklch(92.9% .013 255.508)", "oklch(27.9% .041 260.031)"], // line
  "border-strong": ["oklch(86.9% .022 252.894)", "oklch(37.2% .044 257.287)"], // line-strong
  // Use Dispatch's slate-500 palette shade for a visible unchecked edge in both schemes.
  "border-choice": ["oklch(55.4% .046 257.417)", "oklch(55.4% .046 257.417)"],
  text: ["oklch(20.8% .042 265.755)", "oklch(96.8% .007 247.896)"], // ink-primary
  "text-muted": ["oklch(37.2% .044 257.287)", "oklch(86.9% .022 252.894)"], // ink-secondary
  accent: ["oklch(68.5% .169 237.323)", "oklch(74.6% .16 232.661)"], // accent
  focus: ["oklch(58.8% .158 241.966)", "oklch(74.6% .16 232.661)"], // focus
  primary: ["oklch(50% .134 242.749)", "oklch(50% .134 242.749)"], // primary
  "on-primary": ["#fff", "#fff"], // on-accent
  attention: ["oklch(76.9% .188 70.08)", "oklch(76.9% .188 70.08)"], // rail-needs-you
  "attention-text": ["oklch(47.3% .137 46.201)", "oklch(87.9% .169 91.605)"], // warning-ink
  "attention-tint": ["oklch(98.7% .022 95.277)", "oklch(27.9% .077 45.635)"], // callout-warning
  danger: ["oklch(51.4% .222 16.935)", "oklch(71.2% .194 13.428)"], // danger
  success: ["oklch(50.8% .118 165.612)", "oklch(76.5% .177 163.223)"], // success
  progress: ["oklch(68.5% .169 237.323)", "oklch(68.5% .169 237.323)"], // status-in-progress
  merged: ["#57534e", "#cad5e2"], // page-muted, used by the issue header's merged PR word
};
