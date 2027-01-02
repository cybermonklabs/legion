import { useRef, useState } from "react";
import { flushSync } from "react-dom";

export type PhoneSearch = ReturnType<typeof usePhoneSearch>;

export function usePhoneSearch(query: string | undefined) {
  /** The search box, so `f` can land the reader's focus in it from anywhere on the page. */
  const searchRef = useRef<HTMLInputElement>(null);
  // On a phone the search box stands in the bar while it is open, and only Close search shuts
  // it: emptying the box keeps it, with the focus and the phone's keyboard in it. Inbox search
  // and `f` open it, and so does a search the address brings (a link, a reload, Back), read as
  // the address changes rather than on every render, so the empty search Close search writes
  // does not open it again.
  const [phoneSearching, setPhoneSearching] = useState((query ?? "") !== "");
  const [addressSearch, setAddressSearch] = useState(query);
  if (query !== addressSearch) {
    setAddressSearch(query);
    if ((query ?? "") !== "") setPhoneSearching(true);
  }
  /** Opens the phone bar's search box with the focus in it: the box is drawn in this commit, so
   *  the reader types at once. */
  const openPhoneSearch = () => {
    flushSync(() => setPhoneSearching(true));
    searchRef.current?.focus();
  };
  return {
    field: searchRef,
    open: openPhoneSearch,
    searching: phoneSearching,
    setSearching: setPhoneSearching,
  };
}
