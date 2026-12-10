#!/bin/sh
# Monit check: exit 1 if the shixo-msn backup did not finish OK in the last 26h.
# Also fires if the log is gone (e.g. container rebuild wiped /var/log).
LOG=/var/log/shixo-msn-backup.log
[ -f "$LOG" ] || { echo "backup log $LOG missing"; exit 1; }
[ -n "$(find "$LOG" -mmin -1560)" ] || { echo "no backup run in 26h"; exit 1; }
tail -n1 "$LOG" | grep -q -- '<- done' || { echo "last backup failed:"; tail -n5 "$LOG"; exit 1; }
echo "ok: $(grep -- '<- done' "$LOG" | tail -n1)"
