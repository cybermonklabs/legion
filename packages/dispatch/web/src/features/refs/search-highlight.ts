import { createContext } from "react";

export const SEARCH_HIGHLIGHT_ATTRIBUTE = "data-search-highlight";

export const SEARCH_HIGHLIGHT_SELECTOR = `mark[${SEARCH_HIGHLIGHT_ATTRIBUTE}]`;

export const SearchHighlightClassName = createContext("");
