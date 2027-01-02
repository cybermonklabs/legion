import { createHash } from "node:crypto";
import { existsSync, mkdirSync } from "node:fs";
import { join } from "node:path";

const [root, out, ...names] = process.argv.slice(2);
const { CONTEXT_CHARS, NARRATION_VOICE, narrate } = await import(join(root, "docs/site/media/narration.ts"));
for (const name of names) {
  const walkthrough = (await import(join(root, `docs/site/media/walkthroughs/${name}.ts`))).default;
  const dir = join(out, name, "narration");
  mkdirSync(dir, { recursive: true });
  const lines = walkthrough.sections.flatMap((section: any) =>
    section.narration.map((line: any) => ({
      id: section.id,
      spoken: Object.entries(walkthrough.pronounce ?? {}).reduce(
        (text: string, [written, said]) => text.replaceAll(written, said as string),
        line.text
      ),
    }))
  );
  for (const [index, line] of lines.entries()) {
    const join_ = (from: number, to?: number) => lines.slice(from, to).map((other: any) => other.spoken).join(" ");
    const context = {
      next: join_(index + 1).slice(0, CONTEXT_CHARS),
      previous: join_(0, index).slice(-CONTEXT_CHARS),
    };
    const key = createHash("sha256")
      .update(JSON.stringify([NARRATION_VOICE, line.spoken, context]))
      .digest("hex")
      .slice(0, 16);
    const mp3 = join(dir, `${line.id}-${key}.mp3`);
    const had = existsSync(mp3);
    if (!had && process.env.NARRATE_DRY !== "1") await narrate(line.spoken, mp3, context);
    console.log(name, `${line.id}-${key}`, had ? "had" : "new", line.spoken);
  }
}
process.exit(0);
