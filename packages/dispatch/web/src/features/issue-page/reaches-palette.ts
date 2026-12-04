import { pageMutedText, pageQuietText } from "../../theme/shell-classes";

/** The page's colours of a question's Reaches control (R13): its words and its chevron, and the
 *  line of the list it opens, which `inbox/AskRecipients.tsx` draws where its palette is the
 *  page's, in Details' facts and in an opened document's question card. They live here, beside the
 *  page, so that file keeps `main`'s import of its own colours unchanged. */
export const PAGE_REACHES = { chevron: pageQuietText, text: pageMutedText } as const;
