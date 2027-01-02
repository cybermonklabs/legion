import type { UseQueryResult } from "@tanstack/react-query";
import type { ReactNode, RefObject } from "react";
import { useRetryHandOff } from "../../hooks/useFocusHandOff";
import { standsFailed } from "../refs/reference-target";
import { DetailsErrorLine, retryRead } from "./details-error";

export function HistoryReadLine({
  failed,
  heading,
  notRefreshed,
  read,
  unread,
}: {
  failed: boolean;
  heading: RefObject<HTMLElement | null>;
  notRefreshed: string;
  read: UseQueryResult<unknown>;
  unread: string;
}): ReactNode {
  const handOff = useRetryHandOff(() => heading.current);
  const neverRead = standsFailed(read);
  if (!neverRead && !failed) return null;
  return (
    <DetailsErrorLine
      error={read.error}
      failure={read.errorUpdateCount}
      message={neverRead ? unread : notRefreshed}
      onRetry={retryRead(read)}
      {...handOff}
      retrying={read.isFetching}
    />
  );
}
