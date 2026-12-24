SELECT 'CREATE DATABASE role_generation' WHERE NOT EXISTS (SELECT 1 FROM pg_catalog.pg_database WHERE datname OPERATOR(pg_catalog.=) 'role_generation') \gexec
BEGIN;
SET LOCAL search_path = pg_catalog, pg_temp;
SET LOCAL lock_timeout = '5s';
DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname OPERATOR(pg_catalog.=) 'role_generation_provision') THEN
    CREATE ROLE role_generation_provision LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname OPERATOR(pg_catalog.=) 'role_generation_writer') THEN
    CREATE ROLE role_generation_writer NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname OPERATOR(pg_catalog.=) 'role_generation_service') THEN
    CREATE ROLE role_generation_service LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  END IF;
END $$;
GRANT role_generation_provision TO CURRENT_USER;
ALTER DATABASE role_generation OWNER TO role_generation_provision;
SET LOCAL ROLE role_generation_provision;
REVOKE CONNECT, TEMPORARY ON DATABASE role_generation FROM PUBLIC;
GRANT CONNECT ON DATABASE role_generation TO role_generation_writer;
ALTER DATABASE role_generation SET synchronous_commit = on;
RESET ROLE;
REVOKE role_generation_provision FROM CURRENT_USER;
GRANT role_generation_writer TO role_generation_service;
GRANT rds_iam TO role_generation_provision, role_generation_service;
DO $$ DECLARE reaches pg_catalog.bool; BEGIN
  EXECUTE pg_catalog.format(
    'WITH RECURSIVE m(role) AS ('
    '  SELECT a.roleid FROM pg_catalog.pg_auth_members a WHERE a.member OPERATOR(pg_catalog.=) $1 %1$s'
    '  UNION SELECT a.roleid FROM pg_catalog.pg_auth_members a JOIN m ON a.member OPERATOR(pg_catalog.=) m.role %1$s)'
    ' SELECT EXISTS (SELECT 1 FROM m WHERE m.role OPERATOR(pg_catalog.=) ''rds_iam''::pg_catalog.regrole)',
    CASE WHEN pg_catalog.current_setting('server_version_num')::pg_catalog.int4 OPERATOR(pg_catalog.>=) 160000
      THEN 'AND (a.inherit_option OR a.set_option)' ELSE '' END)
  INTO reaches
  USING (SELECT r.oid FROM pg_catalog.pg_roles r WHERE r.rolname OPERATOR(pg_catalog.=) current_user);
  IF reaches THEN RAISE EXCEPTION 'the master would reach rds_iam; refusing';
  END IF;
END $$;
COMMIT;
