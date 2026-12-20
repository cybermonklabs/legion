-- Old registrations have no verified account; only an applied, verified registration fills it.
alter table pod_session_registrars add column verified_account text;
-- The URL of the issuer whose token verified verified_account, written and cleared with it: NULL is
-- no evidence, never the first or the unnamed issuer.
alter table pod_session_registrars add column verified_issuer text;
