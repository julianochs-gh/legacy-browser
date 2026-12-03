#!/usr/bin/env bash
# Builds the Go engine and the Android 4.0 APK without Gradle, then smoke-tests the engine.
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION_CODE="${GITHUB_RUN_NUMBER:-1}"
VERSION_NAME="1.0.${VERSION_CODE}"
OUT=out
rm -rf build "$OUT" app/assets
mkdir -p build/res build/gen build/classes build/dex "$OUT" app/assets

echo "::group::Engine (Go)"
go version
(
  cd engine
  go get golang.org/x/net@latest golang.org/x/image@latest github.com/go-shiori/go-readability@latest
  go mod tidy
  go vet ./...
  CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 \
    go build -trimpath -ldflags="-s -w" -o ../app/assets/engine .
  CGO_ENABLED=0 go build -o ../build/engine-host .
)
ls -la app/assets/engine
cp engine/go.mod engine/go.sum "$OUT/" || true
echo "::endgroup::"

echo "::group::Smoke test"
LEGACY_TOKEN=tok ./build/engine-host > build/smoke.log 2>&1 &
PID=$!
for i in $(seq 1 20); do
  PORT=$(grep -oP 'ENGINE_READY \K[0-9]+' build/smoke.log || true)
  [ -n "$PORT" ] && break
  sleep 0.5
done
B="http://127.0.0.1:${PORT}/tok"
fail=0
check_page() { # url name
  local f="build/page-$2.html"
  local code
  code=$(curl -sL -o "$f" -w '%{http_code}' "$B/v?u=$(python3 -c 'import urllib.parse,sys;print(urllib.parse.quote(sys.argv[1],safe=""))' "$1")")
  local scripts; scripts=$(grep -oic '<script' "$f" || true)
  local handlers; handlers=$(grep -oiE '\son[a-z]+=' "$f" | wc -l || true)
  local external; external=$(grep -oiE '(src|href)="https?://' "$f" | wc -l || true)
  echo "$2: HTTP $code, $(wc -c < "$f") bytes, <script>: $scripts, on*-handler: $handlers, direct external refs: $external"
  head -c 300 "$f"; echo; echo
  if [ "$scripts" != "0" ] || [ "$handlers" != "0" ]; then echo "!! $2 not sanitized"; fail=1; fi
}
curl -fsS "$B/home" -o build/home.html && echo "home ok ($(wc -c < build/home.html) bytes)"
check_page "https://example.com/" example
check_page "https://de.wikipedia.org/wiki/Berlin" wikipedia
check_page "https://www.tagesschau.de/" tagesschau
check_page "http://neverssl.com/" plainhttp
curl -s "$B/set?mode=reader" >/dev/null
check_page "https://de.wikipedia.org/wiki/Android_(Betriebssystem)" reader
curl -s "$B/set?mode=normal" >/dev/null
IMG=$( (grep -oE "/tok/i\?u=[^\"']+" build/page-wikipedia.html || true) | head -1 | sed 's/&amp;/\&/g')
if [ -n "$IMG" ]; then
  curl -s -o build/img.bin -w 'image: HTTP %{http_code} %{content_type} %{size_download} bytes\n' "http://127.0.0.1:${PORT}${IMG}"
fi
curl -s -o /dev/null -w 'forbidden without token: %{http_code}\n' "http://127.0.0.1:${PORT}/v?u=https://example.com"
curl -s -o build/local.html -w 'loopback blocked: %{http_code}\n' "$B/v?u=http://127.0.0.1:${PORT}/tok/home"
kill $PID || true
echo "--- engine log"; head -40 build/smoke.log
[ "$fail" = 0 ] || { echo "Sanitizer check failed"; exit 1; }
echo "::endgroup::"

echo "::group::CA bundle"
curl -fsSL https://curl.se/ca/cacert.pem -o app/assets/cacert.pem
echo "::endgroup::"

echo "::group::APK"
SDK="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-/usr/local/lib/android/sdk}}"
BT=$(ls -d "$SDK"/build-tools/* | sort -V | tail -1)
PLATFORM=$(ls -d "$SDK"/platforms/android-[0-9]* | grep -v -- '-beta\|-ext\|[a-z]$' | sort -V | tail -1)/android.jar
echo "build-tools: $BT"
echo "platform:    $PLATFORM"

"$BT/aapt2" compile --dir app/res -o build/res/res.zip
"$BT/aapt2" link -o build/base.apk -I "$PLATFORM" \
  --manifest app/AndroidManifest.xml \
  --java build/gen -A app/assets \
  --version-code "$VERSION_CODE" --version-name "$VERSION_NAME" \
  build/res/res.zip

javac -encoding UTF-8 -source 8 -target 8 -nowarn -Xlint:-options \
  -bootclasspath "$PLATFORM" -classpath "$PLATFORM" \
  -d build/classes $(find app/src build/gen -name '*.java')

"$BT/d8" --release --min-api 14 --lib "$PLATFORM" --output build/dex $(find build/classes -name '*.class')

cp build/base.apk build/unsigned.apk
(cd build/dex && zip -q ../unsigned.apk classes.dex)
"$BT/zipalign" -f -p 4 build/unsigned.apk build/aligned.apk

# Signing key: a GitHub secret if configured, otherwise the key in the repo.
KS=ci/release.jks; KS_PASS=legacybrowser; KS_ALIAS=legacybrowser
if [ -n "${KEYSTORE_B64:-}" ]; then
  echo "$KEYSTORE_B64" | base64 -d > build/secret.jks
  KS=build/secret.jks; KS_PASS="$KEYSTORE_PASS"; KS_ALIAS="${KEYSTORE_ALIAS:-legacybrowser}"
  echo "signing with key from GitHub secret"
fi
"$BT/apksigner" sign --ks "$KS" --ks-pass "pass:$KS_PASS" --key-pass "pass:$KS_PASS" \
  --ks-key-alias "$KS_ALIAS" --min-sdk-version 14 --out "$OUT/LegacyBrowser.apk" build/aligned.apk
rm -f build/secret.jks "$OUT"/*.idsig
"$BT/apksigner" verify --min-sdk-version 14 --verbose "$OUT/LegacyBrowser.apk" | head -3
ls -la "$OUT"
echo "::endgroup::"
