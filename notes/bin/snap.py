import subprocess,sys,time
dsn=sys.argv[1]
def q(sql):
    r=subprocess.run(["psql","-XqAt",dsn,"-c",sql],capture_output=True,text=True); return (r.stdout+r.stderr).strip()
print("server", q("show server_version"))
for name,sql in (("simple","select pg_backend_pid() from pg_advisory_xact_lock(771050799);\n"),("extended","select pg_backend_pid() from pg_advisory_xact_lock($1) \\bind 771050799 \\g\n")):
    p=subprocess.Popen(["psql","-XqAt",dsn],stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=subprocess.STDOUT,text=True,bufsize=1)
    p.stdin.write("begin;\n"+sql); p.stdin.flush(); pid=p.stdout.readline().strip(); time.sleep(.5)
    print(name, pid, "state|no snapshot|lock held:", q(f"select state, backend_xmin is null, (select count(*) from pg_locks l where l.pid=a.pid and locktype='advisory') from pg_stat_activity a where pid={pid}"))
    p.stdin.write("rollback;\n\\q\n"); p.stdin.flush(); p.wait(10)
