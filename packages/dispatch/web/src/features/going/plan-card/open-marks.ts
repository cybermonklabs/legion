const PAIRED = ["**", "__", "~~"] as const;
const SINGLE = ["*", "_"] as const;

type Mark = (typeof PAIRED)[number] | (typeof SINGLE)[number] | "`";

function isWordCharacter(character: string | undefined): boolean {
  return character !== undefined && /[\p{L}\p{N}]/u.test(character);
}

function isSpace(character: string | undefined): boolean {
  return character === undefined || /\s/u.test(character);
}

function markAt(text: string, at: number): Mark | undefined {
  if (text[at] === "`") return "`";
  return (
    PAIRED.find((mark) => text.startsWith(mark, at)) ?? SINGLE.find((mark) => text[at] === mark)
  );
}

function openMarks(block: string): Mark[] {
  const open: Mark[] = [];
  let at = 0;
  while (at < block.length) {
    const mark = markAt(block, at);
    if (mark === undefined) {
      at += 1;
      continue;
    }
    const before = block[at - 1];
    const after = block[at + mark.length];
    at += mark.length;
    if (open.at(-1) === "`") {
      if (mark === "`") open.pop();
      continue;
    }
    if (mark === "`") {
      open.push(mark);
      continue;
    }
    const inWord = mark.startsWith("_") && isWordCharacter(before) && isWordCharacter(after);
    if (inWord) continue;
    if (open.at(-1) === mark && !isSpace(before)) {
      open.pop();
    } else if (!isWordCharacter(before) && (!isSpace(after) || after === undefined)) {
      open.push(mark);
    }
  }
  return open;
}

export function closeOpenMarks(words: string): string {
  const fences = words.split("\n").filter((line) => line.trimStart().startsWith("```")).length;
  if (fences % 2 === 1) return words;
  const blockStart = words.lastIndexOf("\n\n") + 1;
  const block = words.slice(blockStart);
  const open = openMarks(block);
  if (open.length === 0) return words;
  let shown = words;
  while (open.length > 0 && shown.endsWith(open.at(-1) ?? "")) {
    const mark = open.pop() ?? "";
    shown = shown.slice(0, shown.length - mark.length);
  }
  return shown + [...open].reverse().join("");
}
