alter table sessions
    add column definition_origin text not null default '',
    add column definition_digest text not null default '',
    add constraint sessions_definition_source check ((definition_origin = '') = (definition_digest = ''));
