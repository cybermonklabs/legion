import { pageMutedText } from "../../theme/shell-classes";

/** The page's colour of a question's Reaches heading and subscriber line (R13), which
 *  `inbox/AskRecipients.tsx` draws in Details' facts and in an opened document's question card.
 *  It lives beside the page so the shared list keeps its main palette unchanged. */
export const PAGE_REACHES = { text: pageMutedText } as const;
