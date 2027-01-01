import { useState } from "react";

/**
 * The words each named thing showed on this visit, so that a thing that goes keeps its room and
 * nothing around it moves: for a name in `shown`, the words it shows now; for a name no longer in
 * it, the words it showed last. Another `subject`, such as another issue, keeps nothing from the
 * one before, and neither does the next load of the page.
 */
export function useKeptWords(
  shown: Readonly<Record<string, string>>,
  subject: string
): Readonly<Record<string, string>> {
  const [kept, setKept] = useState({ subject, words: shown });
  const sameSubject = kept.subject === subject;
  if (!sameSubject || Object.entries(shown).some(([name, words]) => kept.words[name] !== words)) {
    const words = sameSubject ? { ...kept.words, ...shown } : shown;
    // React draws again at once with the new state, before anything is painted.
    setKept({ subject, words });
    return words;
  }
  return kept.words;
}
