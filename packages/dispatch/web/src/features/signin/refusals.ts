import type { PasskeyRefusal } from "@legion/contracts";

import { ApiError, NetworkError, RequestTimeoutError } from "../../api/client";

export interface CeremonyRefusal {
  readonly message: string;
  readonly retry: boolean;
  readonly signIn?: boolean;
}

const newLink = "Ask an administrator for a new link.";
const refusals: Partial<Record<PasskeyRefusal, CeremonyRefusal>> = {
  INVITATION_UNKNOWN: { message: `This link has ended or is unknown. ${newLink}`, retry: false },
  INVITATION_USED: {
    message: `This link has been used already. Sign in with your passkey. ${newLink}`,
    retry: false,
    signIn: true,
  },
  INVITATION_EXPIRED: { message: `This link has lapsed. ${newLink}`, retry: false },
  INVITATION_NOT_LISTED: { message: `This invitation has ended. ${newLink}`, retry: false },
  PASSKEY_MEMBER_OWNS: {
    message: "Transfer the projects or access groups you own before enrolling a passkey.",
    retry: false,
  },
  RESTRICTED_MEMBER_UNAVAILABLE: {
    message:
      "This email belongs to a full member, and an invitation makes no full member a limited one. Ask an administrator to register it as a full member.",
    retry: false,
  },
  NOT_LISTED: {
    message: "This email is no longer invited. Its passkeys have been removed.",
    retry: false,
  },
  WORKSPACE_ADDRESS: {
    message: "This Workspace email signs in with Google, not a passkey.",
    retry: false,
  },
  PASSKEY_UNKNOWN: { message: `Dispatch does not know this passkey. ${newLink}`, retry: false },
  PASSKEY_SIGN_COUNT: {
    message: `This passkey's sign-in count did not advance. ${newLink}`,
    retry: false,
  },
  PASSKEY_REFUSED: { message: "Dispatch could not verify the passkey.", retry: false },
  MEMBERSHIP_UNREADABLE: {
    message: "Dispatch could not read the invitations. Try again.",
    retry: true,
  },
  CEREMONY_EXPIRED: { message: "This request has ended. Try again.", retry: true },
  SIGNIN_SUPERSEDED: { message: "This sign-in has ended. Try again.", retry: true },
  PASSKEY_RATE_LIMITED: {
    message: "Too many passkey requests. Wait a moment, then try again.",
    retry: true,
  },
  SIGNIN_UNCONFIGURED: {
    message: "Passkey sign-in is not available in this deployment.",
    retry: false,
  },
  ORIGIN_REFUSED: { message: "Dispatch refused this request's origin.", retry: false },
  FORWARDED_FOR_INVALID: {
    message: "Dispatch could not verify this request's address.",
    retry: false,
  },
};

export function ceremonyRefusal(error: unknown, ceremony: "create" | "get"): CeremonyRefusal {
  if (error instanceof ApiError) {
    if (ceremony === "create" && error.code === "SIGNIN_SUPERSEDED") {
      return {
        message: `This enrollment link was used. Sign in with your passkey. ${newLink}`,
        retry: false,
        signIn: true,
      };
    }
    const known = refusals[error.code as PasskeyRefusal];
    if (known !== undefined) return known;
    return {
      message: `Dispatch could not finish the passkey request (${error.code ?? error.status}). Try again.`,
      retry: true,
    };
  }
  if (error instanceof NetworkError || error instanceof RequestTimeoutError) {
    return { message: "Dispatch could not be reached. Try again.", retry: true };
  }
  if (error instanceof Error && error.name === "NotAllowedError") {
    return {
      message: ceremony === "create" ? "No passkey was made." : "No passkey was used.",
      retry: true,
    };
  }
  if (error instanceof Error && error.name === "InvalidStateError" && ceremony === "create") {
    return {
      message: "This device already holds a passkey for this email.",
      retry: false,
      signIn: true,
    };
  }
  return { message: "Your browser could not finish the passkey request. Try again.", retry: true };
}
