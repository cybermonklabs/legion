import { ButtonLink } from "@legion/design/ui";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { textSecondaryOnCanvas } from "../../theme/shell-classes";
import { useDocumentTitle } from "./useDocumentTitle";

interface NotFoundWords {
  backLabel?: string;
  backTo?: string;
  detail?: string;
  title?: string;
}

export function NotFoundView({
  backTo = "/",
  backLabel = "Back to inbox",
  detail = "That link doesn\x27t match a page in Dispatch.",
  heading: Heading,
  title = "Page not found",
}: NotFoundWords & { heading: "h1" | "h2" }): ReactNode {
  return (
    <section>
      <Heading className="mb-2 text-xl font-semibold">{title}</Heading>
      <p className={textSecondaryOnCanvas}>{detail}</p>
      <div className="mt-4 flex">
        <ButtonLink render={<Link to={backTo} />} variant="primary">
          {backLabel}
        </ButtonLink>
      </div>
    </section>
  );
}

export function NotFoundPage(words: NotFoundWords): ReactNode {
  useDocumentTitle("Not found · Dispatch");
  return <NotFoundView {...words} heading="h1" />;
}
