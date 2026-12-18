import NodeFS from 'node:fs'
import NodePath from 'node:path'
import { SITE_URL, collectHtmlFiles, findDistRoot, routeForHtmlFile } from './dist.mjs'

// Vocs only emits <link rel="canonical"> and <meta property="og:url"> when
// `baseUrl` is set, but `baseUrl` also injects a <base> tag that breaks asset
// resolution on non-prod origins (see vocs.config.ts). This post-build step
// injects both tags into the prerendered HTML instead.
const distRoot = findDistRoot('inject-seo-head')

let injected = 0
for (const rel of collectHtmlFiles(distRoot)) {
  const route = routeForHtmlFile(rel)
  if (route === '/404') continue
  const file = NodePath.join(distRoot, rel)
  const url = route === '/' ? `${SITE_URL}/` : `${SITE_URL}${route}`
  const html = NodeFS.readFileSync(file, 'utf8')
  if (html.includes('rel="canonical"')) continue
  const tags = `<link rel="canonical" href="${url}"/><meta property="og:url" content="${url}"/>`
  NodeFS.writeFileSync(file, html.replace('</head>', `${tags}</head>`))
  injected += 1
}

console.log(`inject-seo-head: injected canonical + og:url into ${injected} pages`)
