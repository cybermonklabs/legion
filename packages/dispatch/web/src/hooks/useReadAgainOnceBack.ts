import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";

import { type PageRead, readUnansweredAgain } from "../api/page-error";

export function useReadAgainOnceBack(reads: readonly PageRead[]): void {
  const client = useQueryClient();
  const old = useRef<readonly string[]>([]);
  useEffect(() => {
    const before = old.current;
    old.current = reads.filter(({ kind }) => kind === "old").map(({ hash }) => hash);
    if (before.length === 0 || old.current.length > 0) return;
    const back = (hash: string) =>
      reads.some((read) => read.hash === hash && read.kind === "current");
    if (before.every(back)) readUnansweredAgain(client);
  });
}
