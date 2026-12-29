-- packages/envoy/internal/cipher/store/migrations/0073_pane_session_registrar_person.up.sql
-- The person a pane session name belongs to: the one the exchange entry of the machine that first
-- registered it named then (oauthstore.Store.RegisterPaneSession). Any machine whose entry names
-- that person registers the name; another person's machine is refused (409
-- SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR). machine stays the machine that first registered it.
-- A row 0070 wrote has no person, since the broker's configuration, not the database, says whom a
-- machine acts for: the broker holds such a name for the person its machine's entry names now,
-- and records that person on the first registration it lets through.
alter table pane_session_registrars add column person text check (person <> '');
