BEGIN;
SET LOCAL search_path = pg_catalog, pg_temp;
SET LOCAL lock_timeout = '5s';
DO $$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname OPERATOR(pg_catalog.=) 'agent_secrets_broker') THEN
    CREATE ROLE agent_secrets_broker LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM pg_catalog.pg_roles WHERE rolname OPERATOR(pg_catalog.=) 'agent_secrets_backup') THEN
    CREATE ROLE agent_secrets_backup LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS;
  END IF;
END $$;
-- Giving an object to the broker role needs membership in it; the REVOKE below drops it again.
GRANT agent_secrets_broker TO CURRENT_USER;
-- A1's two default-privilege rows, for what the master creates in public; a role changes its own
-- defaults without any privilege on the schema.
ALTER DEFAULT PRIVILEGES FOR ROLE CURRENT_USER IN SCHEMA public REVOKE ALL ON TABLES FROM agent_secrets_broker;
ALTER DEFAULT PRIVILEGES FOR ROLE CURRENT_USER IN SCHEMA public REVOKE ALL ON SEQUENCES FROM agent_secrets_broker;
ALTER DATABASE agent_secrets OWNER TO agent_secrets_broker;
ALTER SCHEMA public OWNER TO agent_secrets_broker;
DO $$ DECLARE o record; BEGIN
  -- Tables, partitions, views, materialized views, foreign tables and sequences. Indexes follow
  -- their table, and so does a sequence a column owns (its pg_depend row names the column).
  FOR o IN
    SELECT c.oid::pg_catalog.regclass AS name FROM pg_catalog.pg_class c
    WHERE c.relnamespace OPERATOR(pg_catalog.=) 'public'::pg_catalog.regnamespace
      AND c.relowner OPERATOR(pg_catalog.=) (SELECT r.oid FROM pg_catalog.pg_roles r WHERE r.rolname OPERATOR(pg_catalog.=) current_user)
      AND c.relkind OPERATOR(pg_catalog.=) ANY (ARRAY['r', 'p', 'v', 'm', 'f', 'S']::pg_catalog."char"[])
      AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_depend d
        WHERE d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_class'::pg_catalog.regclass
          AND d.objid OPERATOR(pg_catalog.=) c.oid
          AND d.refobjsubid OPERATOR(pg_catalog.<>) 0
          AND d.deptype OPERATOR(pg_catalog.=) ANY (ARRAY['a', 'i']::pg_catalog."char"[]))
  LOOP
    EXECUTE pg_catalog.format('ALTER TABLE %s OWNER TO agent_secrets_broker', o.name);
  END LOOP;
  -- Enums, domains, standalone composite types and base types. An array type follows its element
  -- type, a multirange its range, and a relation's row type its relation.
  FOR o IN
    SELECT t.oid::pg_catalog.regtype AS name FROM pg_catalog.pg_type t
    WHERE t.typnamespace OPERATOR(pg_catalog.=) 'public'::pg_catalog.regnamespace
      AND t.typowner OPERATOR(pg_catalog.=) (SELECT r.oid FROM pg_catalog.pg_roles r WHERE r.rolname OPERATOR(pg_catalog.=) current_user)
      AND t.typtype OPERATOR(pg_catalog.<>) 'm'
      AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_type e WHERE e.typarray OPERATOR(pg_catalog.=) t.oid)
      AND NOT EXISTS (
        SELECT 1 FROM pg_catalog.pg_class c
        WHERE c.oid OPERATOR(pg_catalog.=) t.typrelid AND c.relkind OPERATOR(pg_catalog.<>) 'c')
  LOOP
    EXECUTE pg_catalog.format('ALTER TYPE %s OWNER TO agent_secrets_broker', o.name);
  END LOOP;
  FOR o IN
    SELECT p.oid::pg_catalog.regprocedure AS name FROM pg_catalog.pg_proc p
    WHERE p.pronamespace OPERATOR(pg_catalog.=) 'public'::pg_catalog.regnamespace
      AND p.proowner OPERATOR(pg_catalog.=) (SELECT r.oid FROM pg_catalog.pg_roles r WHERE r.rolname OPERATOR(pg_catalog.=) current_user)
  LOOP
    EXECUTE pg_catalog.format('ALTER ROUTINE %s OWNER TO agent_secrets_broker', o.name);
  END LOOP;
END $$;
-- The broker connects as the database's owner; the backup needs the grant.
GRANT CONNECT ON DATABASE agent_secrets TO agent_secrets_backup;
-- The backup reads this database and nothing else. pg_read_all_data is cluster-wide, so on a
-- server that also holds another application's database the backup's login, whose rds-db:connect
-- names the server and the user rather than a database, would read that one too; a database that
-- was given it before this line takes it away again. The grants run as the broker, which owns the
-- database and the schema by now and which the master is still a member of here, and the default
-- privileges carry them to what the broker makes later. The broker keeps its objects in public
-- alone, which is the schema the dump reads.
REVOKE pg_read_all_data FROM agent_secrets_backup;
SET LOCAL ROLE agent_secrets_broker;
REVOKE CONNECT, TEMPORARY ON DATABASE agent_secrets FROM PUBLIC;
GRANT CONNECT ON DATABASE agent_secrets TO SESSION_USER;
GRANT USAGE ON SCHEMA public TO agent_secrets_backup;
GRANT SELECT ON ALL TABLES IN SCHEMA public TO agent_secrets_backup;
GRANT SELECT ON ALL SEQUENCES IN SCHEMA public TO agent_secrets_backup;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO agent_secrets_backup;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON SEQUENCES TO agent_secrets_backup;
RESET ROLE;
-- The master gives up any membership in the two roles before the transaction ends.
REVOKE agent_secrets_broker FROM current_user;
REVOKE agent_secrets_backup FROM current_user;
GRANT rds_iam TO agent_secrets_broker, agent_secrets_backup;
-- The master must keep its password login, and RDS sends the login of a member of rds_iam to IAM
-- authentication, so the master must not reach rds_iam. On PostgreSQL 16 and later, CREATE ROLE
-- makes the master a member of each role it creates WITH ADMIN OPTION alone, which it cannot
-- revoke, so through the two roles the GRANT above puts in rds_iam it reaches rds_iam that way;
-- AWS's own setup of an IAM database user (CREATE USER, then GRANT rds_iam) leaves the master in
-- the same state. So there the check counts only a membership with INHERIT or SET, which lets the
-- master act as the role: counting every one refused every run. That RDS keeps a master in that
-- state on its password is AWS's documented setup, not a check this file can make; the README's
-- "The bootstrap and the master's login" says how to confirm it once. Before 16 a membership has
-- no such options, so every one counts.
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
-- The run's own outcome, checked before COMMIT: the master owns nothing in public (nor the database
-- or the schema) and keeps no default privileges, or the whole transaction rolls back naming the
-- first offender. A range type's constructor functions cannot trip it: PostgreSQL gives them to the
-- bootstrap superuser (rdsadmin on Aurora), not to the role that creates the type.
DO $$ DECLARE master pg_catalog.oid; offender pg_catalog.text; BEGIN
  SELECT r.oid INTO master FROM pg_catalog.pg_roles r WHERE r.rolname OPERATOR(pg_catalog.=) current_user;
  SELECT o.what INTO offender FROM (
    SELECT pg_catalog.pg_describe_object('pg_catalog.pg_database'::pg_catalog.regclass, d.oid, 0) AS what
    FROM pg_catalog.pg_database d
    WHERE d.datname OPERATOR(pg_catalog.=) pg_catalog.current_database() AND d.datdba OPERATOR(pg_catalog.=) master
    UNION ALL
    SELECT pg_catalog.pg_describe_object('pg_catalog.pg_namespace'::pg_catalog.regclass, n.oid, 0)
    FROM pg_catalog.pg_namespace n
    WHERE n.nspname OPERATOR(pg_catalog.=) 'public' AND n.nspowner OPERATOR(pg_catalog.=) master
    UNION ALL
    SELECT pg_catalog.pg_describe_object('pg_catalog.pg_class'::pg_catalog.regclass, c.oid, 0)
    FROM pg_catalog.pg_class c
    WHERE c.relnamespace OPERATOR(pg_catalog.=) 'public'::pg_catalog.regnamespace AND c.relowner OPERATOR(pg_catalog.=) master
    UNION ALL
    SELECT pg_catalog.pg_describe_object('pg_catalog.pg_type'::pg_catalog.regclass, t.oid, 0)
    FROM pg_catalog.pg_type t
    WHERE t.typnamespace OPERATOR(pg_catalog.=) 'public'::pg_catalog.regnamespace AND t.typowner OPERATOR(pg_catalog.=) master
    UNION ALL
    SELECT pg_catalog.pg_describe_object('pg_catalog.pg_proc'::pg_catalog.regclass, p.oid, 0)
    FROM pg_catalog.pg_proc p
    WHERE p.pronamespace OPERATOR(pg_catalog.=) 'public'::pg_catalog.regnamespace AND p.proowner OPERATOR(pg_catalog.=) master
    UNION ALL
    SELECT pg_catalog.pg_describe_object('pg_catalog.pg_default_acl'::pg_catalog.regclass, a.oid, 0)
    FROM pg_catalog.pg_default_acl a
    WHERE a.defaclrole OPERATOR(pg_catalog.=) master
  ) o LIMIT 1;
  IF offender IS NOT NULL THEN
    RAISE EXCEPTION 'the master still owns something in public; refusing: %', offender;
  END IF;
  RAISE NOTICE 'the master owns nothing in public and keeps no default privileges';
END $$;
COMMIT;
