# Issue 22 release audit

Source: [GitHub issue #22](https://github.com/Alaxay8/routeflux/issues/22).

Date: 2026-11-10. Branch: `dev`. The metrics cleanup was committed as
`359d1fc`; XHTTP and audit follow-up changes remain uncommitted. No push,
production-router update, release publication, or issue closure was performed.

## Release decision

All planned local gates passed on the audited working tree. The changes are
ready for a staged rollout. The release must include the uncommitted XHTTP and
audit follow-up fixes; `359d1fc` contains the metrics cleanup only.

Close issue #22 after publishing the fix and confirming a smoke test on the
updated production router. The physical router and masked provider endpoint
were outside this stage's authorized test scope.

## Confirmed defects and repairs

| Finding | Reproduction | Repair |
| --- | --- | --- |
| XHTTP import discarded transport settings | Import/store/generate regression tests failed for URI, JSON, and old stored links. | Preserve the complete JSON settings object, recover old URI settings from `RawQuery`, and retain JSON number precision. |
| Rejected config disconnected an existing runtime | Application test observed Xray stop, DNS teardown, firewall teardown, and Zapret disable after validation rejection. | Classify pre-activation errors and retain the current connection; defer fallback shutdown until candidate verification. Preflight rejection also leaves an idle runtime unchanged, regardless of the persisted connected flag. |
| Auto-mode cache restored removed metrics | Removing an inactive subscription left two cached health entries while persisted state retained only one. | Apply the same inventory-based retention policy to file state and merged auto-mode cache. |
| Import diagnostics echoed VLESS credentials | Malformed multi-line/base64 XHTTP input and malformed VLESS URLs exposed UUID and encryption parameters. | Report a line number and cause; redact the URL in `url.Error` while preserving error types. Regression tests cover URI, JSON, base64, and real CLI failures. |
| Validation diagnostics exposed XHTTP credentials | Regression test found Authorization, Cookie, custom header, and download-header values in the returned diagnostic. | Redact sensitive fields and all nested HTTP header values. |
| Large validation errors could inflate stored health again | A rejected configuration produced an error exceeding 64 KiB. | Bound captured process output to 64 KiB, withhold overflow, and limit sanitized details to 4 KiB. |
| Missing executable was reported as rejected config | Missing-binary test returned an incompatible-config hint even though Xray never ran. | Add the hint only for a real process exit error; preserve process and context error causes. |
| Legacy PID-file Xray could survive a procd script replacement | Installer migration test found no old-service stop before replacement. | Validate the archive, stop the daemon and owned legacy service, and restore that service on an unsuccessful installer migration. IPK hooks stop the owned legacy PID before unpacking. |
| IPK container was rejected by OpenWrt | Real `opkg install` returned `Malformed package file` for the former ar container. | Emit the gzip/TAR layout used by the [OpenWrt opkg archive reader](https://lxr.openwrt.org/source/opkg-lede/libbb/unarchive.c); enforce its three-member structure in a regression test and install the result in the VM. |
| IPK upgrades retained an old runtime or daemon | The package had no pre-unpack legacy-service migration and did not replace an already running daemon. | Add guarded preinst/postinst migration, preserve inactive-service behavior, and retain restart intent for a failed configure retry. Real IPK installation and reinstallation check daemon/Xray PID replacement and encrypted traffic. |
| Real encrypted traffic was not a CI/release gate | Workflows ran ordinary tests with opt-in integration tests skipped. | Build the pinned Xray and run local traffic tests in both workflows. |

The previously modified bundled Xray init script has not been edited during this
work. Its fresh-start, respawn, reload, migration, and reboot behavior is included
in the OpenWrt audit rather than inferred from shell syntax alone.

## Test-harness repairs

The deeper runs also exposed existing test defects: console input echo was
mistaken for command completion, nonzero console exit statuses were ignored,
UI assertions used obsolete profile labels and inspected collapsed node rows,
and the direct-copy VM fixture omitted installer-provisioned routing packages.
These checks now wait for actual command results, inspect the current UI, and
install the required guest packages. Console login with and without a password
has regression coverage. The VM now waits for procd service and LAN-interface
registration before changing UCI or calling init scripts; the console can appear
before first-boot network configuration exists. Individual console commands have deadlines to expose setup failures promptly. Completion
also waits for a full interactive shell prompt; acting on a partial prompt could
drop the first byte of the next command. This has a regression test. A leading
newline synchronizes input after console activation. A virtual
hardware RNG supplies host entropy to the guest; otherwise first-boot Dropbear
key generation could stall before the kernel RNG initialized. None of these
fixture repairs changes production UI. The release audit uses a dedicated Go
HTTP fixture server so its lifetime is independent of the LuCI web service.

Reboot verification sends the reboot command once and waits for a different
kernel boot ID over SSH. It does not restart networking or services after boot;
those extra commands could interfere with the fixture's startup. A regression
test covers a fast reboot and the expected SSH disconnect.

A controlled transport check fetched the same guest `luci.js` file with six
concurrent fresh connections per batch. Direct QEMU HTTP forwarding returned
23 successful responses and 7 connection resets out of 30 requests; an SSH
forward to the same guest web server returned all 30 responses successfully,
with identical 29,562-byte bodies. No RouteFlux command or view participated in
this check. Browser tests therefore access LuCI through an SSH tunnel; direct
Chrome-to-QEMU HTTP forwarding is not claimed as a passing release gate.

## Verification matrix

| Check | Evidence / current result |
| --- | --- |
| Formatting, static checks, unit/release/LuCI tests | `make lint` and `gofmt -l internal test` passed after repairs. |
| Runtime coverage thresholds | Backend 71.6%, probe 82.4%, application 71.9%; all above repository thresholds. |
| Race detector | Full uncached `go test -race -count=1 ./...` passed. A pre-existing speed-test fixture race was repaired by joining HTTP handlers before reading counters. |
| URI and JSON round-trip | Checks host, path, mode, full nested `extra`, XMUX, download settings, encryption, and exact large integer retention. |
| Real encrypted traffic | Pinned Xray `v26.7.28`, source commit `5ca6f4b7d4dc20a881d4330e498892697627ec0c`, delivered local HTTP data after URI/JSON import and FileStore save/load. A legacy stored link without the new settings field also recovered its transport parameters and delivered data. |
| Negative controls | Wrong key, disabled encryption, and a simulation of the old dropped transport settings cannot reach the target. The old-settings simulation reproduces the connection failure. |
| Cancellation, resource limits, and opt-in contract | Synchronized running-process cancellation and oversized-output tests pass. An explicitly enabled integration run with a missing Xray fails rather than skipping. |
| Fuzzing | 1,406,107 XHTTP query normalization executions in 15 seconds; no failure. |
| Release packaging | RouteFlux and bundled Xray artifacts built for MIPSLE soft-float, x86-64, and AArch64, including UPX packaging. Six TAR bundles and three gzip/TAR IPKs have the expected architecture, metadata, executable ownership/modes, and safe paths. Executable payloads match the selected binaries exactly; no runtime state or credential files are bundled. UPX integrity tests pass for all three Xray binaries. |
| OpenWrt CLI/rpcd/procd | Passed in OpenWrt 24.10.5 with packaged compressed Xray: CLI import and HTTP data, SIGKILL respawn, reload, rejected candidate preserving PID/config/data, sanitized malformed-import errors without disturbing traffic, 13,000 historical metrics reduced to a status response below 4 KiB, and encrypted traffic after reboot. |
| Legacy-service installer migration | Installer and IPK hook regression tests pass, including failed stop, corrupt installer archive, failed service-start command, configure retry, offline staging, and inactive services. Real installer/IPK migrations passed; old PIDs disappeared, a live IPK reinstall replaced the daemon and Xray, and encrypted traffic resumed. |
| Browser and transparent-routing integration | Passed in OpenWrt 24.10.5 using Chrome through an SSH tunnel: empty/populated subscription pages, routing editor, connection, DNS, nftables/TProxy rules, reboot restore, and disconnect cleanup. |

## Verification commands

```bash
make lint
make coverage-runtime
go test -race -count=1 ./...
make test-xray-integration
go test ./internal/domain -run '^$' -fuzz FuzzResolvedXHTTPQuery -fuzztime=15s -parallel=4
VERSION=0.0.0-audit-20261110 make package-release
export ROUTEFLUX_OPENWRT_ROUTEFLUX_BIN="$PWD/bin/openwrt/x86_64/routeflux"
export ROUTEFLUX_OPENWRT_XRAY_BIN="$PWD/bin/xray/x86_64/xray"
ROUTEFLUX_RUN_OPENWRT_AUDIT=1 go test -timeout=20m -count=1 -v ./test/integration/openwrt -run '^TestOpenWrtReleaseAudit$'
ROUTEFLUX_RUN_OPENWRT_INTEGRATION=1 go test -timeout=25m -count=1 -v ./test/integration/openwrt -run '^TestOpenWrtEndToEnd$'
```

The VM checks require QEMU, SSH/SCP, and network access for guest packages.
Set `ROUTEFLUX_OPENWRT_BROWSER_BIN` when Chrome/Chromium is not on the search path.
The HTTP fixture is a small Go server built automatically for the guest. Its
index document must be readable; the test requires the exact expected body.

## Evidence artifacts

Local generated evidence is retained under `dist/audit-logs/` (unit/static,
race, Xray traffic, packaging, release VM, and browser/routing VM logs).
`dist/audit-artifacts.json` records the nine release archive hashes.
`dist/audit-source-hashes.json` records 239 source/configuration hashes, verified
unchanged throughout the final run. Executed IPK hook contents match the release
IPK hooks; the local migration fixture uses its own test version number.

## Boundaries

The issue author's server hostname is masked and the issue had no additional
comments when checked. Local reproduction verifies this configuration class,
not that server's availability or credentials. Runtime testing used OpenWrt
24.10.5 on x86-64; MIPSLE and AArch64 were compiled and packaged, without physical
hardware execution. Older JSON imports whose settings were already discarded
require reimport; stored links recover their settings from `RawQuery`.

Retain rollback capability for the initial production smoke test. No production
router update, publication, push, issue comment, or issue closure was performed.


## Physical router follow-up (2026-11-11)

The audited build was subsequently installed on an ASUS RT-AX53U running
OpenWrt 23.05.4 (MIPSLE). The installed importer preserved the supplied encrypted
XHTTP link through disk storage. The generated configuration passed the router's
Xray 26.7.28 validation. An isolated client using VLESS Encryption and XHTTP
`stream-one` reached three HTTPS targets (204, 204, and 200). The same endpoint
with encryption disabled could not establish a connection. No endpoint
credentials are retained in this report.

The active production node and user settings remained unchanged. Test processes
and temporary credentials were removed. Ten repeated native integration runs,
`make lint`, and the complete race-enabled test suite also passed. Repetition
exposed a test fixture port collision: the allocator now retries when a free
TCP port is already occupied for UDP. This follow-up supersedes the earlier
physical-hardware limitation; no publication or issue closure was performed.
