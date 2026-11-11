#!/bin/sh
set -eu

PKG_DIR="${PKG_DIR:-dist/routeflux-ipk}"
ARCH="${ARCH:-mipsel_24kc}"
ROOT_DIR="$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)"
BINARY_PATH="${BINARY_PATH:-${ROOT_DIR}/bin/openwrt/routeflux}"
DATA_DIR="${PKG_DIR}/data"
CONTROL_DIR="${PKG_DIR}/control"
WORK_DIR="${PKG_DIR}/work"
PACKAGE_NAME="${PACKAGE_NAME:-routeflux}"

resolve_version() {
	if [ -n "${VERSION:-}" ]; then
		printf '%s\n' "${VERSION#v}"
		return
	fi

	if command -v git >/dev/null 2>&1; then
		version="$(git -C "${ROOT_DIR}" describe --tags --always --dirty 2>/dev/null || true)"
		if [ -n "${version}" ]; then
			printf '%s\n' "${version#v}"
			return
		fi
	fi

	printf '0.0.0-dev\n'
}

VERSION="$(resolve_version)"
IPK_PATH="${ROOT_DIR}/dist/${PACKAGE_NAME}_${VERSION}_${ARCH}.ipk"
TARBALL_PATH="${ROOT_DIR}/dist/${PACKAGE_NAME}_${VERSION}_${ARCH}.tar.gz"

rm -rf "${PKG_DIR}"
mkdir -p "${ROOT_DIR}/dist"
mkdir -p \
	"${DATA_DIR}" \
	"${DATA_DIR}/usr/bin" \
	"${DATA_DIR}/usr/share/luci/menu.d" \
	"${DATA_DIR}/usr/share/rpcd/acl.d" \
	"${DATA_DIR}/www/luci-static/resources/routeflux" \
	"${DATA_DIR}/www/luci-static/resources/view/routeflux" \
	"${CONTROL_DIR}" \
	"${WORK_DIR}"

cp "${BINARY_PATH}" "${DATA_DIR}/usr/bin/routeflux"
cp -R "${ROOT_DIR}/openwrt/root/." "${DATA_DIR}/"
[ -d "${DATA_DIR}/etc/init.d" ] && find "${DATA_DIR}/etc/init.d" -type f -exec chmod 0755 {} \;
[ -d "${DATA_DIR}/usr/libexec" ] && find "${DATA_DIR}/usr/libexec" -type f -exec chmod 0755 {} \;
cp "${ROOT_DIR}/luci-app-routeflux/root/usr/share/luci/menu.d/luci-app-routeflux.json" \
	"${DATA_DIR}/usr/share/luci/menu.d/luci-app-routeflux.json"
cp "${ROOT_DIR}/luci-app-routeflux/root/usr/share/rpcd/acl.d/luci-app-routeflux.json" \
	"${DATA_DIR}/usr/share/rpcd/acl.d/luci-app-routeflux.json"
cp "${ROOT_DIR}/luci-app-routeflux/htdocs/luci-static/resources/routeflux/"*.js \
	"${DATA_DIR}/www/luci-static/resources/routeflux/"
cp "${ROOT_DIR}/luci-app-routeflux/htdocs/luci-static/resources/view/routeflux/subscriptions.js" \
	"${DATA_DIR}/www/luci-static/resources/view/routeflux/subscriptions.js"
cp "${ROOT_DIR}/luci-app-routeflux/htdocs/luci-static/resources/view/routeflux/firewall.js" \
	"${DATA_DIR}/www/luci-static/resources/view/routeflux/firewall.js"
cp "${ROOT_DIR}/luci-app-routeflux/htdocs/luci-static/resources/view/routeflux/dns.js" \
	"${DATA_DIR}/www/luci-static/resources/view/routeflux/dns.js"
cp "${ROOT_DIR}/luci-app-routeflux/htdocs/luci-static/resources/view/routeflux/overview.js" \
	"${DATA_DIR}/www/luci-static/resources/view/routeflux/overview.js"
cp "${ROOT_DIR}/luci-app-routeflux/htdocs/luci-static/resources/view/routeflux/diagnostics.js" \
	"${DATA_DIR}/www/luci-static/resources/view/routeflux/diagnostics.js"
cp "${ROOT_DIR}/luci-app-routeflux/htdocs/luci-static/resources/view/routeflux/zapret.js" \
	"${DATA_DIR}/www/luci-static/resources/view/routeflux/zapret.js"
cp "${ROOT_DIR}/luci-app-routeflux/htdocs/luci-static/resources/view/routeflux/settings.js" \
	"${DATA_DIR}/www/luci-static/resources/view/routeflux/settings.js"
cp "${ROOT_DIR}/luci-app-routeflux/htdocs/luci-static/resources/view/routeflux/about.js" \
	"${DATA_DIR}/www/luci-static/resources/view/routeflux/about.js"

cat > "${CONTROL_DIR}/control" <<EOF
Package: ${PACKAGE_NAME}
Version: ${VERSION}
Architecture: ${ARCH}
Maintainer: Alexey
License: MIT
Section: net
Priority: optional
Description: RouteFlux OpenWrt subscription proxy manager with LuCI frontend files
EOF

cat > "${CONTROL_DIR}/preinst" <<'EOF'
#!/bin/sh
set -eu

[ -z "${IPKG_INSTROOT:-}" ] || exit 0
[ -x /etc/init.d/xray ] || exit 0
grep -Fq 'PIDFILE="/var/run/xray.pid"' /etc/init.d/xray || exit 0
grep -Fq 'ROUTEFLUX_XRAY_BINARY' /etc/init.d/xray || exit 0
legacy_pid="$(cat /var/run/xray.pid 2>/dev/null || true)"
case "${legacy_pid}" in ''|*[!0-9]*) exit 0 ;; esac
[ "${legacy_pid}" -gt 1 ] || exit 0
kill -0 "${legacy_pid}" 2>/dev/null || exit 0

# This root-owned marker survives unpacking and is consumed by postinst.
umask 077
printf 'legacy-xray\n' > /var/run/routeflux-ipk-restart-needed
recover_daemon() {
	if [ -x /etc/init.d/routeflux ]; then
		/etc/init.d/routeflux start >/dev/null 2>&1 || true
	fi
	rm -f /var/run/routeflux-ipk-restart-needed
}
if [ -x /etc/init.d/routeflux ] && ! /etc/init.d/routeflux stop; then
	echo 'stop RouteFlux before IPK migration failed' >&2
	recover_daemon
	exit 1
fi
if ! /etc/init.d/xray stop; then
	echo 'stop legacy Xray before IPK migration failed' >&2
	recover_daemon
	exit 1
fi
attempt=0
while kill -0 "${legacy_pid}" 2>/dev/null; do
	attempt=$((attempt + 1))
	if [ "${attempt}" -ge 10 ]; then
		echo 'legacy Xray did not stop; aborting IPK migration' >&2
		recover_daemon
		exit 1
	fi
	sleep 1
done
EOF
chmod 0755 "${CONTROL_DIR}/preinst"

cat > "${CONTROL_DIR}/postinst" <<'EOF'
#!/bin/sh
set -eu

harden_secret_storage() {
	if [ -d /etc/routeflux ]; then
		chmod 0700 /etc/routeflux >/dev/null 2>&1 || true
		for path in \
			/etc/routeflux/subscriptions.json \
			/etc/routeflux/settings.json \
			/etc/routeflux/state.json \
			/etc/routeflux/.routeflux.lock \
			/etc/routeflux/speedtest.lock
		do
			[ -e "${path}" ] && chmod 0600 "${path}" >/dev/null 2>&1 || true
		done
		find /etc/routeflux -maxdepth 1 -type f -name '*.corrupt-*' -exec chmod 0600 {} \; >/dev/null 2>&1 || true
	fi

	for path in /etc/xray/config.json /etc/xray/config.json.last-known-good; do
		[ -e "${path}" ] && chmod 0600 "${path}" >/dev/null 2>&1 || true
	done
}

if [ -z "${IPKG_INSTROOT:-}" ]; then
	chmod 0755 /etc/init.d/routeflux >/dev/null 2>&1 || true
	chmod 0755 /usr/libexec/routeflux-cron >/dev/null 2>&1 || true
	rm -f \
		/www/luci-static/resources/view/routeflux/logs.js \
		>/dev/null 2>&1 || true
	harden_secret_storage
	/usr/libexec/routeflux-cron ensure-xray-log-retention >/dev/null 2>&1 || true
	rm -f /tmp/luci-indexcache
	rm -rf /tmp/luci-modulecache
	/etc/init.d/rpcd reload >/dev/null 2>&1 || true
	/etc/init.d/uhttpd reload >/dev/null 2>&1 || true
	if [ ! -f /var/run/routeflux-ipk-restart-needed ] && /etc/init.d/routeflux status >/dev/null 2>&1; then
		# Retain the intent to restart even if the first configure attempt fails.
		umask 077
		printf 'daemon\n' > /var/run/routeflux-ipk-restart-needed
	fi
	if [ -f /var/run/routeflux-ipk-restart-needed ]; then
		if grep -qx 'legacy-xray' /var/run/routeflux-ipk-restart-needed; then
			/etc/init.d/xray start || { echo 'start Xray after IPK migration failed' >&2; exit 1; }
		fi
		/etc/init.d/routeflux restart || /etc/init.d/routeflux start || { echo 'restart RouteFlux after IPK installation failed' >&2; exit 1; }
		rm -f /var/run/routeflux-ipk-restart-needed
	fi
fi
EOF
chmod 0755 "${CONTROL_DIR}/postinst"

printf '2.0\n' > "${WORK_DIR}/debian-binary"

create_tarball() {
	src_dir="$1"
	out_file="$2"
	out_file_dir="$(CDPATH= cd -- "$(dirname "${out_file}")" && pwd)"
	out_file="${out_file_dir}/$(basename "${out_file}")"

	(
		cd "${src_dir}"
		entries="$(find . -mindepth 1 -maxdepth 1 -print | LC_ALL=C sort)"
		if command -v bsdtar >/dev/null 2>&1; then
			# shellcheck disable=SC2086
			COPYFILE_DISABLE=1 bsdtar --format ustar --uid 0 --gid 0 --uname root --gname root -czf "${out_file}" ${entries}
			return
		fi

		if command -v tar >/dev/null 2>&1; then
			# shellcheck disable=SC2086
			COPYFILE_DISABLE=1 tar --format=ustar --owner=0 --group=0 --numeric-owner -czf "${out_file}" ${entries}
			return
		fi

		printf 'neither bsdtar nor tar is available\n' >&2
		exit 1
	)
}

create_tarball "${CONTROL_DIR}" "${WORK_DIR}/control.tar.gz"
create_tarball "${DATA_DIR}" "${WORK_DIR}/data.tar.gz"
create_tarball "${DATA_DIR}" "${TARBALL_PATH}"

# OpenWrt opkg reads an outer gzip/TAR archive containing these three files.
create_tarball "${WORK_DIR}" "${IPK_PATH}"

echo "Created ${IPK_PATH}"
echo "Created ${TARBALL_PATH}"
