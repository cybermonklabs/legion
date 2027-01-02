import { useKeptWords } from "./kept-room";

export function useKeptCounts(
  tabs: readonly { readonly id: string; readonly count?: number | undefined }[],
  subject = ""
): Readonly<Record<string, string>> {
  return useKeptWords(
    Object.fromEntries(
      tabs.flatMap((tab) => (tab.count === undefined ? [] : [[tab.id, String(tab.count)]]))
    ),
    subject
  );
}
