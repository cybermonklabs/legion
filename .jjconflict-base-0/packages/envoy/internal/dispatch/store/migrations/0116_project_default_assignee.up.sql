-- replaces: 0116_project_default_assignee.up.sql sha256:3fa965d93926e13c13ca94158f02d4bad55765fb8e85dde8c6d8485a499f63e0
-- replaces: 0116_project_default_assignee.up.sql sha256:1ec5798a41dff7c11180e1bfa88c827f80863851c5594a396cde004d9f315c7d
-- replaces: 0116_project_default_assignee.up.sql sha256:358b68adc9d2f9620f0e0ec74e503824e8301e902a5268a5aead884835d6b9c3
alter table projects add column default_assignee text
  check (default_assignee <> '' and default_assignee = lower(default_assignee));
