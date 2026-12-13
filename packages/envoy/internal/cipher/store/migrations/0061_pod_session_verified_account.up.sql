-- Old registrations have no verified account; only an applied, verified registration fills it.
alter table pod_session_registrars add column verified_account text;
