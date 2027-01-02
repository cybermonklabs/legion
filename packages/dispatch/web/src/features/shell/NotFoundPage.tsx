import { ButtonLink } from "@legion/design/ui";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import type { PageRead } from "../../api/page-error";
import { useErrorControl } from "../../components/PageError";
import { textSecondaryOnCanvas } from "../../theme/shell-classes";
import { useDocumentTitle } from "./useDocumentTitle";

interface NotFoundWords {
  backLabel?: string;
  backTo?: string;
  detail?: string;
  reads?: readonly PageRead[];
  title?: string;
}

export function NotFoundView({
  backTo = "/",
  backLabel = "Back to inbox",
  detail = "That link doesn't match a page in Dispatch.",
  heading: Heading,
  reads = [],
  title = "Page not found",
}: NotFoundWords & { heading: "h1" | "h2" }): ReactNode {
  const back = useErrorControl(reads);
  return (
    <section>
      <Heading className="mb-2 text-xl font-semibold">{title}</Heading>
      <p className={textSecondaryOnCanvas}>{detail}</p>
      <div className="mt-4 flex">
        <ButtonLink ref={back} render={<Link to={backTo} />} variant="primary">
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
