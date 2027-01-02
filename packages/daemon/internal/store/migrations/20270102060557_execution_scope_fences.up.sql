-- begin;
-- drop trigger execution_scopes_tree_fence on execution_scopes;
-- drop trigger execution_scopes_truncate_fence on execution_scopes;
-- delete from schema_version where version = 20270102060557;
-- commit;
create trigger execution_scopes_tree_fence after insert or update or delete on execution_scopes
    for each row execute function legion_tree_fence('tree', 'tree');
create trigger execution_scopes_truncate_fence before truncate on execution_scopes
    for each statement execute function legion_tree_fence();
