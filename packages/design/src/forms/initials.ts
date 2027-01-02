const GRAPHEMES = new Intl.Segmenter();
const ICON = /\p{Extended_Pictographic}|\p{Regional_Indicator}|\u20E3/u;
const LETTER = /^[\p{L}\p{N}]/u;

function charactersOf(text: string): string[] {
  return Array.from(GRAPHEMES.segment(text), ({ segment }) => segment);
}

function letterOf(word: string): string[] {
  const letter = charactersOf(word).find((one) => !ICON.test(one) && LETTER.test(one));
  if (letter === undefined) return [];
  const capital = letter.toUpperCase();
  return [charactersOf(capital).length === 1 ? capital : letter];
}

export function initialsOf(name: string): string {
  const [lead = ""] = charactersOf(name.trimStart());
  if (ICON.test(lead)) return lead;
  const initials = name.split(/\s+/u).flatMap(letterOf).slice(0, 2);
  return initials.length === 0 ? lead : initials.join("");
}
