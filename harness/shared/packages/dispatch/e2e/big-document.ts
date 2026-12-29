const SECTIONS = 600;
export const BLOCKS = SECTIONS * 3 + 4;
export const FIRST = "Intro paragraph";
export const LAST = "Outside paragraph";
export const TYPED = "abcdefghijklmnopqrst";

export function bigDocument(): string {
  const blocks = [FIRST, "# Top"];
  for (let i = 0; i < SECTIONS; i++) {
    blocks.push(
      `## Section ${i}`,
      `Paragraph ${i} with some words in it.`,
      `- Item ${i}a\n  - Child ${i}`
    );
  }
  blocks.push("# End", LAST);
  return `${blocks.join("\n\n")}\n`;
}
