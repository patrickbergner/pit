#!/usr/bin/env bash
# Builds the release packages from what build.sh left in the project directory: one zip per platform that holds
# pit-<version>/ with the binary under its plain name (pit or pit.exe), readme.txt and the licenses, and
# SHA256SUMS.txt over them. Run build.sh first; this script builds none of the binaries.
set -euo pipefail

# Every path below is written from the project directory.
cd "$(dirname "${BASH_SOURCE[0]}")/.."

for tool in go unzip sha256sum; do
    if ! command -v "$tool" >/dev/null 2>&1; then
        echo "error: $tool not found on PATH" >&2
        exit 1
    fi
done

VERSION=$(tr -d '[:space:]' < VERSION)
if [ -z "$VERSION" ]; then
    echo "error: VERSION is empty" >&2
    exit 1
fi

DIST="dist"
STAGE="$DIST/stage"
ROOT="pit-$VERSION"

# Reproducible archives: every file gets the commit's timestamp.
SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct 2>/dev/null || date +%s)}"

# The platform as the archive's name has it, the binary build.sh made, and its name in the package
TARGETS=(
    "windows-amd64 pit-windows-amd64.exe pit.exe"
    "windows-arm64 pit-windows-arm64.exe pit.exe"
    "linux-amd64   pit-linux-amd64       pit"
    "linux-arm64   pit-linux-arm64       pit"
    "macos-arm64   pit-macos-arm64       pit"
)

# What is packed besides the binary and readme.txt
FILES=(LICENSE LICENSES-third-party.txt)

rm -rf "$STAGE"
rm -f "$DIST"/pit-*.zip "$DIST"/SHA256SUMS.txt

for target in "${TARGETS[@]}"; do
    read -r platform binary exe <<< "$target"
    if [ ! -f "$binary" ]; then
        echo "error: $binary is not here; run ./build.sh first" >&2
        exit 1
    fi

    dir="$STAGE/$platform/$ROOT"
    mkdir -p "$dir"
    cp "$binary" "$dir/$exe"
    cp "${FILES[@]}" "$dir/"
    # Windows packages get their readme.txt with CRLF line ends.
    if [[ "$platform" == windows-* ]]; then
        sed 's/\r*$/\r/' "$DIST/readme.txt" > "$dir/readme.txt"
    else
        cp "$DIST/readme.txt" "$dir/readme.txt"
    fi

    archive="$DIST/pit-$VERSION-$platform.zip"
    go run ./tools/zip -exec "$exe" -time "$SOURCE_DATE_EPOCH" "$archive" "$dir"

    # Read the archive back and check what is actually in it.
    actual="$(unzip -Z1 "$archive" | grep -v '/$' | LC_ALL=C sort)"
    expected="$(printf '%s\n' "$ROOT/$exe" "$ROOT/readme.txt" "${FILES[@]/#/$ROOT/}" | LC_ALL=C sort)"
    if [ "$actual" != "$expected" ]; then
        echo "error: unexpected layout in $archive" >&2
        diff <(printf '%s\n' "$expected") <(printf '%s\n' "$actual") >&2 || true
        exit 1
    fi
    mode="$(unzip -Z "$archive" "$ROOT/$exe" | awk '{ print $1 }')"
    if [ "$mode" != "-rwxr-xr-x" ]; then
        echo "error: $ROOT/$exe in $archive has mode $mode, not -rwxr-xr-x" >&2
        exit 1
    fi

    echo "Packaged $archive"
done

rm -rf "$STAGE"

(cd "$DIST" && sha256sum pit-"$VERSION"-*.zip > SHA256SUMS.txt)

echo "Done: pit $VERSION, ${#TARGETS[@]} packages in $DIST/"
