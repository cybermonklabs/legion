-- replaces: 0058_artifact_versions_search_trigger.up.sql sha256:03987b77eb7622ed7c0201275578c0d7e6ca8c3bacb2a5c1332e4c7fc79954bc
-- replaces: 0058_artifact_versions_search_trigger.up.sql sha256:0c6b5a27b8dcb864e6aa2bdd71e0af7c326a38b617974204bc192d07fcd755b5
-- replaces: 0058_artifact_versions_search_trigger.up.sql sha256:25c29c67a65235bc797d09d5b15415698d281746bac6c29623fc66d3f7bb9089
alter table artifact_versions alter column search drop expression;
create function artifact_versions_search() returns trigger language plpgsql as $$
begin
  new.search := to_tsvector('english', regexp_replace(search_text(new.markdown), '(?s):::ask\{.*?:::', '', 'g'));
  return new;
end $$;
create trigger artifact_versions_search before insert or update of markdown on artifact_versions
  for each row execute function artifact_versions_search();
