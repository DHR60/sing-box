#!/usr/bin/env bash
set -euo pipefail

if [[ -n "${1-}" ]]; then
  track="$1"
else
  branches=$(git branch -r --contains HEAD)
  if echo "$branches" | grep -q 'origin/dhr60-stable'; then
    track=stable
  elif echo "$branches" | grep -q 'origin/dhr60-testing'; then
    track=testing
  elif echo "$branches" | grep -q 'origin/dhr60-oldstable'; then
    track=oldstable
  else
    echo "ERROR: HEAD is not on any known release branch (stable/testing/oldstable)" >&2
    exit 1
  fi
fi

if [[ "$track" == "stable" ]]; then
  tag=$(git describe --tags --exact-match HEAD 2>/dev/null || true)
  if [[ -n "$tag" && "$tag" == *"-"* ]]; then
    track=beta
  fi
fi

case "$track" in
  stable)    name=sing-box;           docker_tag=latest ;;
  beta)      name=sing-box-beta;      docker_tag=latest-beta ;;
  testing)   name=sing-box-testing;   docker_tag=latest-testing ;;
  oldstable) name=sing-box-oldstable; docker_tag=latest-oldstable ;;
esac

echo "track=${track} name=${name} docker_tag=${docker_tag}" >&2
echo "TRACK=${track}" >> "$GITHUB_ENV"
echo "NAME=${name}" >> "$GITHUB_ENV"
echo "DOCKER_TAG=${docker_tag}" >> "$GITHUB_ENV"
