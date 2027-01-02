export const TOKEN_PATH = "/v1/oauth/token";

export const GRANT_TYPE_TOKEN_EXCHANGE = "urn:ietf:params:oauth:grant-type:token-exchange";

export const EXCHANGE_CLIENT_ID = "dispatch-token-exchange";

export const FORM_SESSION = "session";

export const FORM_LAUNCHER_CREDENTIAL = "launcher_credential";

export const FORM_LAUNCHER_CREDENTIAL_DECLINED = "false";

export const FORM_PROJECTS = "projects";

export const FORM_SCOPE = "scope";

export const SCOPE_READ = "read";

export const SCOPE_APPROVE = "approve";

export const FORM_AS_OF = "as_of";

export const FORM_APPROVE = "approve";

export const FORM_PATHS = "envoy_paths";

export const FORM_MEMBER = "envoy_member";

export const FORM_REPLACES = "envoy_replaces";

export const ANSWER_PROJECTS_REQUIRED = "projects_required";
export const ANSWER_ISSUED_PROJECTS = "issued_projects";
export const ANSWER_PROJECTS = "projects";

export const PATH_TRY_AGAIN = "try_again";

export const PATH_ANOTHER_LIST = "another_list";

export function isPathPlace(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

const LIST_PARTS = ["projects", "access", "identity"];

export function knownListParts(said: string): string {
  const words = said.split(" ");
  return LIST_PARTS.filter((part) => words.includes(part)).join(" ");
}

export const HEADER_DPOP_HOLDER = "DPoP-Holder";

export const SUBJECT_TOKEN_TYPE_KUBERNETES =
  "urn:envoy:params:oauth:token-type:kubernetes-service-account";

export const SUBJECT_TOKEN_TYPE_GOOGLE = "urn:envoy:params:oauth:token-type:google-identity";

export const SUBJECT_TOKEN_TYPE_GITHUB = "urn:envoy:params:oauth:token-type:github-workflow-run";

/** RFC 8693's type for a JWT: a token that a Cipher provider of kind oidc verifies against its configured issuers. */
export const SUBJECT_TOKEN_TYPE_JWT = "urn:ietf:params:oauth:token-type:jwt";

export const SUBJECT_TOKEN_TYPE_PANE = "urn:envoy:params:oauth:token-type:pane-session";

export const SUBJECT_TOKEN_TYPE_PERSON = "urn:envoy:params:oauth:token-type:person-google-identity";

export const ACTOR_TOKEN_TYPE_MACHINE = "urn:envoy:params:oauth:token-type:machine-google-identity";

export const TOKEN_TYPE_DPOP = "DPoP";

export const FORM_REQUESTED_TOKEN_TYPE = "requested_token_type";

export const TOKEN_TYPE_PROXY_PLACEHOLDER = "urn:envoy:params:oauth:token-type:proxy-placeholder";

export const TOKEN_TYPE_NOT_APPLICABLE = "N_A";

export const PLACEHOLDER_PREFIX = "agent-secrets-placeholder-";

export const PROXY_APPROVE_NAME = "DISPATCH_APPROVE_TOKEN";

export const SUBJECT_TYPE_ACCESS = "urn:ietf:params:oauth:token-type:access_token";

export const DEVICE_AUTHORIZATION_PATH = "/v1/oauth/device_authorization";

export const GRANT_TYPE_DEVICE_CODE = "urn:ietf:params:oauth:grant-type:device_code";

export const GRANT_TYPE_REFRESH = "refresh_token";

export const MACHINE_LOGIN_CLIENT_ID = "agent-secrets-helper";

export const MACHINE_LOGIN_SCOPE = "machine";

export const DISPATCH_LOGIN_SCOPE = "dispatch";

export const REQUEST_OBJECT_TYPE = "agent-secrets-request+jwt";

export const LAUNCHER_CREDENTIAL_DETAIL = "launcher_credential";

export const REQUEST_OBJECT_LIFETIME_SECONDS = 600;

export const POD_SESSION_NOT_REGISTERED = "pod_session_not_registered";

export const SESSION_NAME_NOT_THIS_REGISTRARS = "session_name_not_this_registrars";
